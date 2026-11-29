package media

import (
	"os/exec"
	"slices"
)

// SingleThread makes an ffmpeg command (not started) use one thread for its
// filters, for each input and for the output: work that goes on while
// someone watches leaves the processor to playback. A command without an
// input is left as it is. The output must be the command's last argument:
// that is where its limit goes.
func SingleThread(cmd *exec.Cmd) {
	if cmd.Process != nil || !slices.Contains(cmd.Args, "-i") {
		return
	}
	var args []string
	filtered := false
	for i, a := range cmd.Args {
		switch {
		case a == "-i":
			if !filtered {
				filtered = true
				args = append(args, "-filter_threads", "1")
			}
			args = append(args, "-threads", "1")
		case i == len(cmd.Args)-1 && cmd.Args[i-1] != "-i": // the output
			args = append(args, "-threads", "1")
		}
		args = append(args, a)
	}
	cmd.Args = args
}
