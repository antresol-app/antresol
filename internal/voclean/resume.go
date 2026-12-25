package voclean

// The speech model works for longer than the film plays, and a restart of the
// server or a viewer may end its run at any time. What it has given is kept
// in a file as it comes, so the next run goes on from there. Only the model's
// output is kept: the rest (the read, the subtraction, the encoder) takes
// minutes, runs again from the file's start and makes one unbroken track, the
// same as a run that was never cut short.

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/antresol-app/antresol/internal/audioml"
)

const (
	// hopBytes: the speech is kept in records of one hop of the model, each
	// followed by its CRC-32: a record cut short or never written out (a
	// crash of the machine) ends what is kept.
	hopBytes    = 4 * audioml.SpeechHop
	recordBytes = hopBytes + crc32.Size
	// maxKept: files with speech kept for them, the latest worked on (an hour
	// is 0.7 GB): the one under way and one set aside for it.
	maxKept = 2
)

// keptName: DataDir/audio/<file id>-<key>-<original's stream index>.speech;
// a dialogue track's has a d before its index (makeDialogue).
var keptName = regexp.MustCompile(`^\d+-[0-9a-f]{12}-(\d+|d-?\d+)\.speech$`)

// keptPrefix is the start of the names a file's speech is kept under
// (Input.SpeechKept). The key is all the speech depends on: the file as it
// is, the model and how the model is fed.
func keptPrefix(fileID, size, mtime int64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d %d %s %s %d %d", size, mtime, audioml.SpeechModel.Files[0].SHA256, timeline, rate, audioml.SpeechHop))
	return fmt.Sprintf("%d-%s-", fileID, hex.EncodeToString(sum[:6]))
}

// keptPath is where the speech of the original orig is kept; "": nowhere.
func (in Input) keptPath(orig int) string {
	if in.SpeechKept == "" {
		return ""
	}
	return in.SpeechKept + strconv.Itoa(orig) + ".speech"
}

// resumable is speech with its output kept at path. What a run before left
// there is given again without the model, which goes on from the hop before
// its end: a run from there is the same as one from the start only from its
// second hop on (audioml.SpeechHop). resumed (nil: nobody asks) is called
// before the model does. Speech that cannot be kept (a full disk) is not:
// the run goes on without.
func resumable(speech SpeechFunc, path string, resumed func()) SpeechFunc {
	return func(ctx context.Context, in io.Reader, out io.Writer, o audioml.Options) error {
		k, err := openKept(path)
		if err != nil {
			return speech(ctx, in, out, o)
		}
		defer k.close()
		if k.hops > 0 {
			// the read and the output go on in step, as the model's do
			heard := make([]byte, hopBytes)
			for i := range k.hops {
				hop, err := k.hop(i)
				if err != nil {
					return fmt.Errorf("voclean: the speech kept: %w", err)
				}
				if i == k.hops-1 {
					k.last = hop // given in place of the model's first hop
					break
				}
				n, err := io.ReadFull(in, heard)
				if _, werr := out.Write(hop[:n]); werr != nil {
					return werr
				}
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					return nil
				}
				if err != nil {
					return err
				}
			}
			if resumed != nil {
				resumed()
			}
		}
		k.out = out
		return speech(ctx, in, k, o)
	}
}

// keptSpeech is the file the speech is kept in and, as an io.Writer, the
// model's output on its way to out. A Write may outlive the run (see
// speechFeed): the file is under mu and left alone once closed.
type keptSpeech struct {
	out  io.Writer
	hops int    // whole hops there at the start
	last []byte // what is left to give of the last of them

	mu  sync.Mutex
	f   *os.File // nil: closed, or given up
	rec []byte   // the hop being filled
}

// openKept opens or makes the file at path and drops what follows its last
// sound record.
func openKept(path string) (*keptSpeech, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	k := &keptSpeech{f: f}
	for {
		if _, err := k.hop(k.hops); err != nil {
			break
		}
		k.hops++
	}
	end := int64(k.hops) * recordBytes
	if err := f.Truncate(end); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(end, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return k, nil
}

// hop reads the i-th record.
func (k *keptSpeech) hop(i int) ([]byte, error) {
	rec := make([]byte, recordBytes)
	if _, err := k.f.ReadAt(rec, int64(i)*recordBytes); err != nil {
		return nil, err
	}
	if crc32.ChecksumIEEE(rec[:hopBytes]) != binary.LittleEndian.Uint32(rec[hopBytes:]) {
		return nil, errors.New("a broken record")
	}
	return rec[:hopBytes], nil
}

// Write takes the model's output: what is already there goes out as it was
// kept, what follows is kept and goes out.
func (k *keptSpeech) Write(p []byte) (int, error) {
	n := min(len(p), len(k.last))
	if n > 0 {
		if _, err := k.out.Write(k.last[:n]); err != nil {
			return 0, err
		}
		k.last = k.last[n:]
	}
	if n == len(p) {
		return n, nil
	}
	k.keep(p[n:])
	m, err := k.out.Write(p[n:])
	return n + m, err
}

func (k *keptSpeech) keep(p []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for len(p) > 0 && k.f != nil {
		n := min(len(p), hopBytes-len(k.rec))
		k.rec, p = append(k.rec, p[:n]...), p[n:]
		if len(k.rec) < hopBytes {
			return
		}
		k.rec = binary.LittleEndian.AppendUint32(k.rec, crc32.ChecksumIEEE(k.rec))
		if _, err := k.f.Write(k.rec); err != nil {
			// no room for it: given up, the space goes to the track itself
			k.f.Close()
			_ = os.Remove(k.f.Name())
			k.f = nil
		}
		k.rec = k.rec[:0]
	}
}

func (k *keptSpeech) close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.f != nil {
		k.f.Close()
		k.f = nil
	}
}

// speechStale picks from names (keptName) the files of speech nobody waits
// for: all but the maxKept latest worked on of those a track is still to be
// cleaned (or tried again) with, from the file as it is.
func (w *Worker) speechStale(ctx context.Context, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT DISTINCT file_id, orig_index, file_size, file_mtime FROM cleaned_audio
		WHERE state='queued' OR (state='failed' AND retry_at IS NOT NULL)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	wanted := map[string]bool{}
	for rows.Next() {
		var file, size, mtime int64
		var orig int
		if err := rows.Scan(&file, &orig, &size, &mtime); err != nil {
			return nil, err
		}
		wanted[Input{SpeechKept: keptPrefix(file, size, mtime)}.keptPath(orig)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	drows, err := w.DB.QueryContext(ctx, `SELECT file_id, audio_index, file_size, file_mtime FROM dialogue_speech
		WHERE state='queued' OR (state='failed' AND retry_at IS NOT NULL)`)
	if err != nil {
		return nil, err
	}
	defer drows.Close()
	for drows.Next() {
		var file, size, mtime int64
		var idx int
		if err := drows.Scan(&file, &idx, &size, &mtime); err != nil {
			return nil, err
		}
		wanted[Input{SpeechKept: keptPrefix(file, size, mtime) + "d"}.keptPath(idx)] = true
	}
	if err := drows.Err(); err != nil {
		return nil, err
	}
	at := map[string]time.Time{} // zero, the oldest: not wanted
	for _, n := range names {
		if st, err := os.Stat(filepath.Join(w.dir(), n)); err == nil && wanted[n] {
			at[n] = st.ModTime()
		}
	}
	names = slices.Clone(names)
	slices.SortFunc(names, func(a, b string) int { return at[b].Compare(at[a]) })
	return names[min(len(at), maxKept):], nil
}
