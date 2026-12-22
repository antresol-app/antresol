package media

import (
	"os/exec"
	"reflect"
	"testing"
)

func TestSingleThread(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("/bin/ffmpeg", "-nostdin", "-i", "a", "-ss", "1", "-i", "b", "-f", "null", "-")
	lowPriorityWith(cmd, "/usr/bin/nice", "/usr/bin/ionice")
	SingleThread(cmd)
	want := []string{"/usr/bin/ionice", "-c", "3", "/usr/bin/nice", "-n", "19", "/bin/ffmpeg", "-nostdin",
		"-filter_threads", "1", "-threads", "1", "-i", "a", "-ss", "1", "-threads", "1", "-i", "b", "-f", "null", "-threads", "1", "-"}
	if !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("args %q", cmd.Args)
	}

	// no output named: nothing goes between -i and its file
	cmd = exec.Command("/bin/ffmpeg", "-i", "a")
	SingleThread(cmd)
	if want := []string{"/bin/ffmpeg", "-filter_threads", "1", "-threads", "1", "-i", "a"}; !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("input only: %q", cmd.Args)
	}

	// not an ffmpeg command line
	cmd = exec.Command("/bin/echo", "hi")
	SingleThread(cmd)
	if want := []string{"/bin/echo", "hi"}; !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("no input: %q", cmd.Args)
	}

	// a started command is left as it is
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	cmd = exec.Command("sh", "-c", "true", "sh", "-i", "a", "b")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	before := len(cmd.Args)
	SingleThread(cmd)
	if len(cmd.Args) != before {
		t.Fatalf("started: %q", cmd.Args)
	}
}
