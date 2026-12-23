package media

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// mp4box is a box of the payload.
func mp4box(typ string, payload ...[]byte) []byte {
	p := bytes.Join(payload, nil)
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(p)))
	return append(append(b, typ...), p...)
}

// gopFile is an fMP4 GOP file as ffmpeg writes it (track 1, first frame at
// base+cto) with frames bytes of mdat: head is all before them.
func gopFile(base uint64, cto uint32, frames int) (head []byte) {
	be := binary.BigEndian
	tfhd := mp4box("tfhd", []byte{0, 0, 0, 0}, be.AppendUint32(nil, 1))
	tfdt := mp4box("tfdt", []byte{1, 0, 0, 0}, be.AppendUint64(nil, base))
	trun := mp4box("trun", []byte{0, 0, 0x08, 0}, be.AppendUint32(nil, 1), be.AppendUint32(nil, cto))
	moof := mp4box("moof", mp4box("mfhd", make([]byte, 8)), mp4box("traf", tfhd, tfdt, trun))
	head = append(mp4box("styp", []byte("msdh\x00\x00\x00\x00")), mp4box("sidx", make([]byte, 24))...)
	head = append(head, moof...)
	return append(be.AppendUint32(head, uint32(8+frames)), "mdat"...)
}

// The GOP files of a 4K film are tens of megabytes, and a dozen are looked at
// on every seek: their frames are never held in memory. (Not parallel: it
// measures memory.)
func TestGOPFilesAreNotReadIntoMemory(t *testing.T) {
	dir := t.TempDir()
	const frames = 24 << 20
	names := []string{"seg00000.m4s", "seg00001.m4s"}
	for i, n := range names {
		head := gopFile(uint64(1000*i), 40, frames)
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, head, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, int64(len(head)+frames)); err != nil {
			t.Fatal(err)
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	pts, err := fmp4FirstPTS(filepath.Join(dir, names[1]), fmp4Video{track: 1, scale: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if err := assemble(dir, "vseg00000.m4s", names, true); err != nil {
		t.Fatal(err)
	}
	if err := assemble(dir, "vseg00000.ts", names, false); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if pts != 1.04 {
		t.Errorf("first frame at %v s, want 1.04", pts)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 8<<20 {
		t.Errorf("%d MB allocated for files of %d MB", got>>20, frames>>20)
	}
}

// keptBoxes is what a listed segment holds of a GOP file, cut in memory.
func keptBoxes(t *testing.T, b []byte, first bool) (out []byte) {
	t.Helper()
	for len(b) > 0 {
		n := int(binary.BigEndian.Uint32(b))
		if n < 8 || n > len(b) {
			t.Fatalf("a box of %d bytes, %d left", n, len(b))
		}
		if typ := string(b[4:8]); typ != "sidx" && (typ != "styp" || first) {
			out = append(out, b[:n]...)
		}
		b = b[n:]
	}
	return out
}

// A segment assembled from ffmpeg's GOP files is their moof/mdat pairs (and
// the first one's styp), byte for byte; from MPEG-TS files, all of them.
func TestAssembleIsByteExact(t *testing.T) {
	t.Parallel()
	ff := needFFmpeg(t)
	clip := irregularClip(t, ff, "mkv", 20)
	for _, fmp4 := range []bool{true, false} {
		dir := t.TempDir()
		d := Decision{Mode: "remux", VideoCopy: true, VideoCodec: "h264", AudioIndex: 1, AudioCopy: true, FMP4: fmp4}
		args := remuxArgs(BuildArgsThrottled("none", clip, d, 0, dir, Throttle{}), d, 0, 1)
		if b, err := exec.Command(ff, args...).CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v %s", args, err, b)
		}
		parts := currentRun(dir).names
		if len(parts) < 3 {
			t.Fatalf("GOP files %v", parts)
		}
		var want []byte
		for i, p := range parts {
			b, err := os.ReadFile(filepath.Join(dir, p))
			if err != nil {
				t.Fatal(err)
			}
			if fmp4 {
				b = keptBoxes(t, b, i == 0)
			}
			want = append(want, b...)
		}
		if err := assemble(dir, "out", parts, fmp4); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "out")); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("fmp4=%v: %d bytes, want %d (%v)", fmp4, len(got), len(want), err)
		}
		if !fmp4 {
			continue
		}
		// a file cut short is refused
		b, _ := os.ReadFile(filepath.Join(dir, parts[0]))
		for _, n := range []int{len(b) - 1, 4} {
			os.WriteFile(filepath.Join(dir, "cut.m4s"), b[:n], 0o644)
			if err := assemble(dir, "bad", []string{"cut.m4s"}, true); err == nil {
				t.Fatalf("a file of %d of %d bytes was taken", n, len(b))
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "bad")); err == nil {
			t.Fatal("a half segment was left")
		}
	}
}
