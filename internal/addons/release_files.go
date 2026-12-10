package addons

import (
	"context"
	"errors"
	"os"
	"slices"
	"syscall"

	"github.com/antresol-app/antresol/addonkit"
	"github.com/antresol-app/antresol/internal/auth"
	"github.com/antresol-app/antresol/internal/i18n"
)

// FileReleaser lets go of library files that addons keep, for the media
// optimizer's «Отпустить»: a file an addon keeps is never compressed. What
// keeps a file is the ref an addon put on it, a hold on its path, or a hold
// on another name of the same file (a hard link: a download's copy linked
// into the library). The addon that keeps it is asked to let it go with
// files.release; an addon that does not answer that hook keeps its files.
type FileReleaser struct {
	Refs  *RefStore
	Holds *Holds // nil: nothing is held
	Hooks *Hooks
}

// Refusal codes of FileRefusal.
const (
	// ReleaseKept: something keeps the file that cannot be asked (an addon
	// without files.release, or another name of the file no addon holds).
	ReleaseKept = "kept"
	// ReleaseRefused: the addon said no; Error says why, in its words.
	ReleaseRefused = "refused"
	// ReleaseFailed: the addon did not answer.
	ReleaseFailed = "failed"
)

// FileRefusal says why a file was not let go.
type FileRefusal struct {
	Code  string
	Error string
}

// keeper is one thing that keeps a file: an addon's hold (key) or ref.
type keeper struct {
	addon, key, ref string
}

// keepers finds what keeps each file (id → path) and whether each can be
// asked (its addon answers files.release, on and running).
func (r *FileReleaser) keepers(ctx context.Context, files map[int64]string) (map[int64][]keeper, map[string]bool, error) {
	answering := map[string]bool{}
	if r.Hooks != nil {
		ids, err := r.Hooks.Answering(ctx, "files.release")
		if err != nil {
			return nil, nil, err
		}
		for _, id := range ids {
			answering[id] = true
		}
	}
	out := make(map[int64][]keeper, len(files))
	if len(files) == 0 {
		return out, answering, nil
	}
	ids := make([]int64, 0, len(files))
	for id := range files {
		ids = append(ids, id)
	}
	refs, err := r.Refs.RefsOf(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	for id, ref := range refs {
		out[id] = append(out[id], keeper{addon: ref.Addon, ref: ref.Ref})
	}
	if r.Holds == nil {
		return out, answering, nil
	}
	var linked map[[2]uint64][]keeper // (device, inode) → the holds listing a name of it; built at the first linked file
	for id, path := range files {
		if addon, hold, _, ok := r.Holds.Lookup(path); ok {
			out[id] = appendKeeper(out[id], keeper{addon: addon, key: hold.Key})
		}
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Nlink < 2 {
			continue
		}
		if linked == nil {
			linked = r.linkedHolds()
		}
		ks, found := linked[[2]uint64{uint64(st.Dev), st.Ino}]
		for _, k := range ks {
			out[id] = appendKeeper(out[id], k)
		}
		if !found && len(out[id]) == 0 {
			// another name nothing of an addon holds or names (a link of the
			// admin's own): it stays whatever an addon does. With a ref the
			// addon that put it there is asked: its download is most likely
			// the other name, held outside the file browser's roots.
			out[id] = append(out[id], keeper{})
		}
	}
	return out, answering, nil
}

// linkedHolds indexes the files listed by holds by what they are on the
// disk, so a library file can be told to be one of them under another name.
func (r *FileReleaser) linkedHolds() map[[2]uint64][]keeper {
	out := map[[2]uint64][]keeper{}
	for addon, set := range r.Holds.Sets() {
		for i := range set {
			for _, f := range set[i].Files {
				fi, err := os.Stat(f.Path)
				if err != nil || !fi.Mode().IsRegular() {
					continue
				}
				if st, ok := fi.Sys().(*syscall.Stat_t); ok {
					id := [2]uint64{uint64(st.Dev), st.Ino}
					out[id] = appendKeeper(out[id], keeper{addon: addon, key: set[i].Key})
				}
			}
		}
	}
	return out
}

func appendKeeper(ks []keeper, k keeper) []keeper {
	if slices.Contains(ks, k) {
		return ks
	}
	return append(ks, k)
}

// askable reports whether every keeper of a file can be asked to let it go
// (a file nothing keeps cannot be let go: there is nothing to ask).
func askable(ks []keeper, answering map[string]bool) bool {
	for _, k := range ks {
		if k.addon == "" || !answering[k.addon] {
			return false
		}
	}
	return len(ks) > 0
}

// Releasable reports, for each file (id → path), whether the addons that
// keep it could be asked to let it go.
func (r *FileReleaser) Releasable(ctx context.Context, files map[int64]string) (map[int64]bool, error) {
	ks, answering, err := r.keepers(ctx, files)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]bool, len(files))
	for id := range files {
		out[id] = askable(ks[id], answering)
	}
	return out, nil
}

// Release asks the addons that keep the files (id → path) to let them go:
// one files.release per addon with all its keys and refs, for the profile
// of ctx (its language words a refusal). A file is let go when every
// keeper of it was; the others are in the answer with why.
func (r *FileReleaser) Release(ctx context.Context, files map[int64]string) (map[int64]FileRefusal, error) {
	ks, answering, err := r.keepers(ctx, files)
	if err != nil {
		return nil, err
	}
	refused := map[int64]FileRefusal{}
	asks := map[string]*addonkit.FilesRelease{}
	for id := range files {
		if !askable(ks[id], answering) {
			refused[id] = FileRefusal{Code: ReleaseKept}
			continue
		}
		for _, k := range ks[id] {
			a := asks[k.addon]
			if a == nil {
				a = &addonkit.FilesRelease{Keys: []string{}, Refs: []string{}}
				asks[k.addon] = a
			}
			if k.key != "" && !slices.Contains(a.Keys, k.key) {
				a.Keys = append(a.Keys, k.key)
			}
			if k.ref != "" && !slices.Contains(a.Refs, k.ref) {
				a.Refs = append(a.Refs, k.ref)
			}
		}
	}
	var who *addonkit.User
	if u, ok := auth.UserFrom(ctx); ok {
		who = &addonkit.User{ID: u.ID, UID: u.UID, Name: u.Name, IsAdmin: u.IsAdmin, IsKid: u.IsKid, Lang: i18n.FromContext(ctx)}
	}
	// what each keeper came to: nil let go, else why not
	outcome := map[keeper]*FileRefusal{}
	ids := make([]string, 0, len(asks))
	for id := range asks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, addon := range ids {
		in := asks[addon]
		slices.Sort(in.Keys)
		slices.Sort(in.Refs)
		var ans addonkit.FilesReleaseAnswer
		err := r.Hooks.Call(ctx, addon, "files.release", who, in, &ans)
		var refusal *HookRefusal
		switch {
		case errors.As(err, &refusal):
			// a refusal of the whole call: each of its keepers says it
			for _, k := range in.Keys {
				outcome[keeper{addon: addon, key: k}] = &FileRefusal{Code: ReleaseRefused, Error: refusal.Message}
			}
			for _, ref := range in.Refs {
				outcome[keeper{addon: addon, ref: ref}] = &FileRefusal{Code: ReleaseRefused, Error: refusal.Message}
			}
			continue
		case err != nil:
			r.Hooks.log().Warn("addon hook: files.release", "addon", addon, "err", err)
			for _, k := range in.Keys {
				outcome[keeper{addon: addon, key: k}] = &FileRefusal{Code: ReleaseFailed}
			}
			for _, ref := range in.Refs {
				outcome[keeper{addon: addon, ref: ref}] = &FileRefusal{Code: ReleaseFailed}
			}
			continue
		}
		// what the answer names neither as let go nor as refused is kept:
		// the addon did not say it let it go
		for _, k := range in.Keys {
			if !slices.Contains(ans.Keys, k) {
				outcome[keeper{addon: addon, key: k}] = &FileRefusal{Code: ReleaseFailed}
			}
		}
		for _, ref := range in.Refs {
			if !slices.Contains(ans.Refs, ref) {
				outcome[keeper{addon: addon, ref: ref}] = &FileRefusal{Code: ReleaseFailed}
			}
		}
		for _, x := range ans.Refused {
			why := &FileRefusal{Code: ReleaseRefused, Error: refusalText(x.Error)}
			if x.Key != "" && slices.Contains(in.Keys, x.Key) {
				outcome[keeper{addon: addon, key: x.Key}] = why
			}
			if x.Ref != "" && slices.Contains(in.Refs, x.Ref) {
				outcome[keeper{addon: addon, ref: x.Ref}] = why
			}
		}
	}
	for id := range files {
		if _, done := refused[id]; done {
			continue
		}
		for _, k := range ks[id] {
			if why := outcome[k]; why != nil {
				refused[id] = *why
				break
			}
		}
	}
	return refused, nil
}
