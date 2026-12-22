package voclean

import (
	"context"
	"errors"
	"testing"
)

// Every Why the measure and the reader write reads back as its code.
func TestReason(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]string{
		"layouts differ: 2 and 6 channels":                                    ReasonLayoutsDiffer,
		"stereo: not cleaned by subtraction (waits for the ML step)":          ReasonStereo,
		"1 channels: only 5.1 and 7.1":                                        ReasonMono,
		"4 channels: only 5.1 and 7.1":                                        ReasonLayout,
		"voclean: 3 channels: only 5.1 and 7.1":                               ReasonLayout,
		"too short to measure":                                                ReasonTooShort,
		"at 50%: silent":                                                      ReasonSilent,
		"at 15%: lag 950 ms beyond ±500 ms (another cut)":                     ReasonAnotherCut,
		"at 85%: front residual 0.98/0.97 ≥ 0.60: not laid over the original": ReasonNotLaidOver,
		"at 15%: centre residual 0.10 ≤ 0.25: no voices over the original":    ReasonNoVoices,
		"lag varies 12.0…80.5 ms: drifts (another cut or frame rate)":         ReasonDrifts,
		"no dialogue of the original found to check the centre against":       ReasonNoDialogue,
		"the original's dialogue is not in the centre (gain 0.10, coherence in 0 of 3 windows, mean 0.05): a dub, not a voice-over": ReasonDub,
		ErrBadlyInterleaved.Error(): ReasonInterleaved,
		"something new":             ReasonOther,
		"":                          ReasonOther,
	} {
		if got := Reason(why); got != want {
			t.Errorf("%q: %s, want %s", why, got, want)
		}
	}
}

// NotCleaned lists the failed (with the error kept) and the not eligible
// tracks, with the episode's show and the tracks' layouts; Retry and
// RetryFailed queue the failed ones again, and only those.
func TestWorkerNotCleanedAndRetry(t *testing.T) {
	t.Parallel()
	fx := newWFix(t)
	ctx := context.Background()
	show := fx.item("series", 0, "Тьма", 1, 0, 0)
	season := fx.item("season", show, "Сезон 2", 1, 2, 0)
	fx.file("ep", fx.item("episode", season, "Цикл", 5, 2, 6), probeOf(lfEng, "eng:"))
	fx.file("film", fx.item("movie", 0, "Аватар", 4, 0, 0), probeOf("rus:Кубик:2", "eng::6"))
	fx.file("ok", fx.item("movie", 0, "OK", 3, 0, 0), probeOf(lfEng, "eng:"))
	fx.file("gone", fx.item("movie", 0, "Брат", 2, 0, 0), probeOf(lfEng, "eng:"))
	fx.notEligible["film/1"] = true
	fx.cleanErr["ep/1"] = errors.New("ffmpeg: exit status 1: Invalid data found when processing input")
	fx.cleanErr["gone/1"] = errors.New("boom")
	fx.pass()
	fx.exec(`UPDATE cleaned_audio SET fails=5, retry_at=NULL WHERE file_id=?`, fx.files["gone"])

	list, _, err := fx.w.NotCleaned(ctx, ListLimit)
	if err != nil || len(list) != 3 {
		t.Fatalf("%+v %v", list, err)
	}
	// the failed first, by title (Брат before Тьма), then the not eligible
	if list[0].Title != "Брат" || list[1].Show != "Тьма" || list[2].Title != "Аватар" {
		t.Fatalf("order: %+v", list)
	}
	ep := list[1]
	if ep.State != "failed" || ep.Reason != ReasonFailed || ep.Detail != "ffmpeg: exit status 1: Invalid data found when processing input" ||
		ep.Kind != "episode" || ep.Title != "Цикл" || ep.Season != 2 || ep.Episode != 6 || ep.Fails != 1 || ep.RetryAt == "" ||
		ep.Lang != "rus" || ep.Studio != "LostFilm" || ep.Codec != "eac3" || ep.Channels != 6 || ep.OrigLang != "eng" || ep.OrigChannels != 6 {
		t.Fatalf("episode: %+v", ep)
	}
	if g := list[0]; g.RetryAt != "" || g.Fails != 5 {
		t.Fatalf("given up: %+v", g)
	}
	if f := list[2]; f.State != "not_eligible" || f.Reason != ReasonNotLaidOver || f.Detail != "front residual" || f.Channels != 2 || f.TrackTitle != "Кубик" {
		t.Fatalf("film: %+v", f)
	}

	// a not-eligible track is not retried one by one
	if ok, err := fx.w.Retry(ctx, fx.files["film"], 1); err != nil || ok {
		t.Fatalf("retry not eligible: %v %v", ok, err)
	}
	if ok, err := fx.w.Retry(ctx, fx.files["ep"], 1); err != nil || !ok {
		t.Fatalf("retry: %v %v", ok, err)
	}
	if s, f, r := fx.state("ep", 1); s != "queued" || f != 0 || r.Valid {
		t.Fatalf("ep: %s %d %v", s, f, r)
	}
	var e string
	if err := fx.d.QueryRow(`SELECT error FROM cleaned_audio WHERE file_id=?`, fx.files["ep"]).Scan(&e); err != nil || e != "" {
		t.Fatalf("error kept: %q %v", e, err)
	}
	select {
	case <-fx.w.kick:
	default:
		t.Fatal("retry did not kick a pass")
	}
	if n, err := fx.w.RetryFailed(ctx); err != nil || n != 1 {
		t.Fatalf("retry all: %d %v", n, err)
	}
	if s, _, _ := fx.state("gone", 1); s != "queued" {
		t.Fatalf("gone: %s", s)
	}
	if s, _, _ := fx.state("film", 1); s != "not_eligible" {
		t.Fatalf("film: %s", s)
	}
	// a pass cleans them: the error goes with the failure
	delete(fx.cleanErr, "ep/1")
	delete(fx.cleanErr, "gone/1")
	fx.pass()
	if list, _, _ := fx.w.NotCleaned(ctx, ListLimit); len(list) != 1 || list[0].Title != "Аватар" {
		t.Fatalf("after the pass: %+v", list)
	}
}
