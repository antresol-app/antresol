package iptv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antresol-app/antresol/internal/channels"
)

// scriptModel is a stub model of the categories question: it keeps the
// names of every question and answers as reply says (nil: news for all).
type scriptModel struct {
	mu    sync.Mutex
	asked [][]string
	// reply: the HTTP status and the answer's text ("" with 200: a good one).
	reply func(call int, names []string) (int, string)
}

func (m *scriptModel) calls() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.asked) }

func (m *scriptModel) question(i int) []string { m.mu.Lock(); defer m.mu.Unlock(); return m.asked[i] }

func (m *scriptModel) set(reply func(int, []string) (int, string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply = reply
}

func (m *scriptModel) use(t *testing.T, e *svcEnv) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		_ = json.NewDecoder(r.Body).Decode(&body)
		var names, nums []string
		for _, line := range strings.Split(body.Messages[len(body.Messages)-1].Content, "\n") {
			if x := askLine.FindStringSubmatch(line); x != nil {
				nums, names = append(nums, x[1]), append(names, x[2])
			}
		}
		m.mu.Lock()
		m.asked = append(m.asked, names)
		call, reply := len(m.asked), m.reply
		m.mu.Unlock()
		code, text := http.StatusOK, ""
		if reply != nil {
			code, text = reply(call, names)
		}
		if code != http.StatusOK {
			http.Error(w, "no", code)
			return
		}
		if text == "" {
			ans := map[string]any{}
			for _, n := range nums {
				ans[n] = map[string]any{"c": []string{"news"}, "l": "ru"}
			}
			b, _ := json.Marshal(ans)
			text = string(b)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
	}))
	t.Cleanup(srv.Close)
	l := &channels.LLM{URL: srv.URL + "/v1", Model: "light"}
	e.svc.Model = func(context.Context, channels.Feature, channels.Tier) *channels.LLM { return l }
}

// refusing answers a question with one of bad names in it in prose.
func refusing(bad func(string) bool) func(int, []string) (int, string) {
	return func(_ int, names []string) (int, string) {
		if slices.ContainsFunc(names, bad) {
			return http.StatusOK, "I'm sorry, I can't help with that list."
		}
		return http.StatusOK, ""
	}
}

func status(code int) func(int, []string) (int, string) {
	return func(int, []string) (int, string) { return code, "" }
}

func chName(i int) string { return fmt.Sprintf("Канал %04d", i) }

// bigSource: a source of n channels, all shown.
func (e *svcEnv) bigSource(name, path string, n int) Source {
	e.t.Helper()
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "#EXTINF:-1,%s\nhttp://a.example.test%s/%d.m3u8\n", chName(i), path, i)
	}
	e.p.put(path, b.String())
	yes := true
	src := e.source(name, path, func(s *Source) { s.DefaultShown = &yes })
	e.refresh(src.ID)
	return src
}

func (e *svcEnv) progress() CategoryProgress {
	e.t.Helper()
	p, ok, err := e.svc.CategoryProgress(context.Background())
	if err != nil || !ok {
		e.t.Fatal(ok, err)
	}
	return p
}

// One channel the model will not answer about holds up neither its batch
// nor the ones after it; it is set aside, not stored, and asked again a
// day later.
func TestCategorizeOneChannelTheModelRefuses(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 240)
	m := &scriptModel{reply: refusing(func(n string) bool { return n == chName(100) })}
	m.use(t, e)
	e.svc.Categorize(ctx)
	if p := e.progress(); p != (CategoryProgress{Done: 239, Total: 240, Aside: 1}) {
		t.Fatalf("progress %+v after %d questions", p, m.calls())
	}
	if n := m.calls(); n > 3+2*7 {
		t.Errorf("%d questions for one bad channel", n)
	}
	before := m.calls()
	e.svc.Categorize(ctx)
	e.svc.ResumeAI() // a refresh by hand leaves it aside
	e.svc.Categorize(ctx)
	if m.calls() != before {
		t.Errorf("asked again at once: %d", m.calls()-before)
	}
	var stored int
	if err := e.svc.Store.DB.QueryRow(`SELECT COUNT(*) FROM iptv_channel_ai`).Scan(&stored); err != nil || stored != 239 {
		t.Fatalf("stored %d (%v)", stored, err)
	}
	e.now = e.now.Add(aiAside + time.Minute)
	m.set(nil)
	e.svc.Categorize(ctx)
	if m.calls() != before+1 || !slices.Equal(m.question(before), []string{chName(100)}) || e.progress().Done != 240 {
		t.Fatalf("a day later: %d questions, %+v", m.calls()-before, e.progress())
	}
}

// A block of channels the model will not answer about, at the head of the
// playlist: the rest are answered first, and every bad one ends up aside.
func TestCategorizeARefusedBlockDoesNotHoldTheRest(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 400)
	m := &scriptModel{reply: refusing(func(n string) bool { return n <= chName(100) })}
	m.use(t, e)
	e.svc.Categorize(ctx)
	if p := e.progress(); p.Done < 240 {
		t.Fatalf("the first round: %+v", p)
	}
	for range 60 {
		e.svc.ResumeAI()
		e.svc.Categorize(ctx)
	}
	if p := e.progress(); p != (CategoryProgress{Done: 300, Total: 400, Aside: 100}) {
		t.Fatalf("progress %+v after %d questions", p, m.calls())
	}
}

// A JSON object with nothing about any channel is a bad answer too, not
// «no category» for ever.
func TestCategorizeARefusalInJSONIsNotStored(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 3)
	m := &scriptModel{reply: func(int, []string) (int, string) { return 200, `{"error":"I cannot sort these"}` }}
	m.use(t, e)
	e.svc.Categorize(ctx)
	if p := e.progress(); p.Done != 0 {
		t.Fatalf("progress %+v", p)
	}
}

// A model that always answers rubbish costs a few questions a round, and
// the pause grows.
func TestCategorizeAlwaysBadIsBounded(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 2000)
	m := &scriptModel{reply: refusing(func(string) bool { return true })}
	m.use(t, e)
	e.svc.Categorize(ctx)
	if m.calls() != aiBadRow {
		t.Fatalf("%d questions in the first round", m.calls())
	}
	if p := e.progress(); p.Stopped != StoppedAnswer || p.Done != 0 {
		t.Fatalf("progress %+v", p)
	}
	e.svc.Categorize(ctx)
	if m.calls() != aiBadRow {
		t.Fatalf("no pause: %d", m.calls())
	}
	// a day of ticks: a round per pause, the pause up to an hour
	for range 24 * 6 {
		e.now = e.now.Add(Tick)
		e.svc.Categorize(ctx)
	}
	if n := m.calls(); n > 30*aiBadRow {
		t.Errorf("%d questions in a day", n)
	}
	m.set(nil)
	e.svc.RetryAI()
	for range 4 {
		e.svc.Categorize(ctx)
	}
	if p := e.progress(); p != (CategoryProgress{Done: 2000, Total: 2000}) {
		t.Errorf("after the fix: %+v", p)
	}
}

// A provider that fails stops the round at once, with a pause of minutes
// that grows to an hour; nothing is set aside.
func TestCategorizeProviderDownPausesAndGrows(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 200)
	m := &scriptModel{reply: status(500)}
	m.use(t, e)
	e.svc.Categorize(ctx)
	want := 1
	for _, pause := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		d := pause * time.Minute
		e.now = e.now.Add(d - time.Second)
		e.svc.Categorize(ctx)
		if m.calls() != want {
			t.Fatalf("asked inside the pause of %v: %d", d, m.calls())
		}
		e.now = e.now.Add(time.Second)
		e.svc.Categorize(ctx)
		if want++; m.calls() != want {
			t.Fatalf("not asked after the pause of %v: %d", d, m.calls())
		}
	}
	if p := e.progress(); p != (CategoryProgress{Total: 200, Stopped: StoppedUnavailable}) {
		t.Fatalf("progress %+v", p)
	}
	// a success forgets the growth
	m.set(nil)
	e.now = e.now.Add(aiRetry)
	e.svc.Categorize(ctx)
	if p := e.progress(); p != (CategoryProgress{Done: 200, Total: 200}) {
		t.Fatalf("back: %+v", p)
	}
}

func TestCategorizeStoppedReason(t *testing.T) {
	for code, want := range map[int]string{401: StoppedKey, 403: StoppedKey, 429: StoppedLimit, 502: StoppedUnavailable, 404: StoppedUnavailable} {
		e := newSvcEnv(t)
		e.bigSource("A", "/a.m3u", 2)
		(&scriptModel{reply: status(code)}).use(t, e)
		e.svc.Categorize(context.Background())
		if p := e.progress(); p.Stopped != want {
			t.Errorf("%d: %q, want %q", code, p.Stopped, want)
		}
	}
}

// «No model now» after a failure keeps the failure's reason.
func TestCategorizeKeepsTheReasonWhileTheModelSitsOut(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)
	out := false
	l := &channels.LLM{Chain: &channels.Chain{
		Members: []channels.ChainMember{{ID: "a", LLM: &channels.LLM{URL: srv.URL + "/v1", Model: "light"}}},
		Skip:    func(string) bool { return out },
	}}
	e.svc.Model = func(context.Context, channels.Feature, channels.Tier) *channels.LLM { return l }
	e.svc.Categorize(ctx)
	out = true
	e.now = e.now.Add(aiRetry)
	e.svc.Categorize(ctx)
	if p := e.progress(); p.Stopped != StoppedLimit {
		t.Fatalf("%+v", p)
	}
}

// A source refreshed by hand asks at once, pause or not.
func TestCategorizeResumeIgnoresThePause(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 10)
	m := &scriptModel{reply: status(500)}
	m.use(t, e)
	e.svc.Categorize(ctx)
	m.set(nil)
	e.svc.Categorize(ctx)
	if m.calls() != 1 {
		t.Fatalf("no pause: %d", m.calls())
	}
	e.svc.ResumeAI()
	if p := e.progress(); p.Stopped != "" {
		t.Errorf("resumed: %+v", p)
	}
	e.svc.Categorize(ctx)
	if p := e.progress(); m.calls() != 2 || p.Done != 10 {
		t.Fatalf("after resume: %d, %+v", m.calls(), p)
	}
}

// What arrives while a round runs is not lost: a second call makes the
// round go again, and a resume beats the pause the round ends with.
func TestCategorizeAskedDuringARound(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.bigSource("A", "/a.m3u", 3)
	m := &scriptModel{}
	m.reply = func(call int, _ []string) (int, string) {
		if call == 1 {
			e.svc.ResumeAI()
			e.svc.Categorize(ctx) // returns at once: a round runs
			return 500, ""
		}
		return 200, ""
	}
	m.use(t, e)
	e.svc.Categorize(ctx)
	if p := e.progress(); m.calls() != 2 || p.Done != 3 {
		t.Fatalf("%d questions, %+v", m.calls(), p)
	}
}

// The variants question fails the same way: a cluster the model will not
// answer about holds up no other.
func TestAskVariantsOneRefusedCluster(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.p.put("/ru.m3u", fixture(t))
	src := e.source("RU", "/ru.m3u", func(s *Source) { s.PresetVariants = true })
	e.refresh(src.ID)
	vm := &variantModel{refuse: "Rossiya 1"}
	l := vm.serve(t)
	e.svc.Model = func(context.Context, channels.Feature, channels.Tier) *channels.LLM { return l }
	e.svc.AskVariants(ctx)
	got, _ := e.groupsOf(src)
	if !strings.Contains(got, "ТНТ|TNT") || !strings.Contains(got, "Рен ТВ|REN TV") || strings.Contains(got, "Rossiya 1") {
		t.Fatalf("after %d questions:\n%s", vm.calls(), got)
	}
	n := vm.calls()
	e.svc.AskVariants(ctx)
	if vm.calls() != n {
		t.Errorf("asked again at once")
	}
	e.svc.RetryAI()
	vm.mu.Lock()
	vm.refuse = ""
	vm.mu.Unlock()
	e.svc.AskVariants(ctx)
	if got, _ := e.groupsOf(src); got != withAI {
		t.Errorf("after a retry:\n%s", got)
	}
}

// An answer with no entry at all is bad, not «no channel» for ever; a
// provider that is back is asked after a refresh by hand.
func TestAskVariantsEmptyAnswerAndResume(t *testing.T) {
	e := newSvcEnv(t)
	ctx := context.Background()
	e.p.put("/ru.m3u", fixture(t))
	src := e.source("RU", "/ru.m3u", func(s *Source) { s.PresetVariants = true })
	e.refresh(src.ID)
	vm := &variantModel{empty: true}
	l := vm.serve(t)
	e.svc.Model = func(context.Context, channels.Feature, channels.Tier) *channels.LLM { return l }
	e.svc.AskVariants(ctx)
	var keys int
	if err := e.svc.Store.DB.QueryRow(`SELECT COUNT(*) FROM iptv_variant_ai`).Scan(&keys); err != nil || keys != 0 {
		t.Fatalf("stored %d (%v)", keys, err)
	}
	if vm.calls() > aiBadRow {
		t.Fatalf("%d questions", vm.calls())
	}
	e.svc.RetryAI()
	vm.mu.Lock()
	vm.empty, vm.fail = false, true
	vm.mu.Unlock()
	n := vm.calls()
	e.svc.AskVariants(ctx)
	e.svc.AskVariants(ctx)
	if vm.calls() != n+1 {
		t.Fatalf("a provider down: %d questions", vm.calls()-n)
	}
	vm.mu.Lock()
	vm.fail = false
	vm.mu.Unlock()
	e.svc.ResumeAI()
	e.svc.AskVariants(ctx)
	if got, _ := e.groupsOf(src); got != withAI {
		t.Errorf("after resume:\n%s", got)
	}
}

// A model too slow for a whole batch gets less of it after the pause.
func TestAITimeoutHalvesTheQuestion(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var job aiJob
	var sizes []int
	left := map[int]bool{}
	for i := range 8 {
		left[i] = true
	}
	r := aiRound[int]{
		job: &job, now: func() time.Time { return now }, what: "test",
		key: func(i int) string { return fmt.Sprint(i) }, max: 8, calls: 10,
		ask: func(_ context.Context, part []int) (func() error, error) {
			sizes = append(sizes, len(part))
			if len(part) > 2 {
				return nil, context.DeadlineExceeded
			}
			return func() error {
				for _, i := range part {
					delete(left, i)
				}
				return nil
			}, nil
		},
	}
	for range 4 {
		var todo []int
		for i := range 8 {
			if left[i] {
				todo = append(todo, i)
			}
		}
		if !job.begin(now) {
			t.Fatal("the pause has not ended")
		}
		r.run(context.Background(), todo)
		job.end()
		now = now.Add(aiRetry)
	}
	if want := []int{8, 4, 4, 2, 2, 2, 2}; !slices.Equal(sizes, want) || len(left) != 0 {
		t.Fatalf("asked %v, left %v", sizes, left)
	}
}
