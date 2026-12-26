package channels

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// rawServer answers every chat request with body and status.
func rawServer(t *testing.T, status int, body any) *LLM {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return &LLM{URL: srv.URL + "/v1", Model: "small-one", Key: "sk-secret-123"}
}

func openAIReply(content, finish, refusal string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"finish_reason": finish, "message": map[string]any{"content": content, "refusal": refusal}}}}
}

// A bad answer says which model, why it stopped and how it began, on one
// line without the key; errors.Is and ErrorInfo sort it as before.
func TestAnswerErrorSaysWhy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	long := "I am sorry,\nI can't help with sk-secret-123 " + strings.Repeat("ю", 500)
	for _, c := range []struct {
		name string
		body map[string]any
		is   error
		want []string
	}{
		{"not JSON", openAIReply(long, "stop", ""), errBadAnswer, []string{"the answer is not JSON", "small-one", "stop stop", `I am sorry,\nI can't`}},
		{"cut off", openAIReply(`{"1":{"c":["news"`, "length", ""), errBadAnswer, []string{"stop length", `{\"1\"`}},
		{"empty", openAIReply("", "length", ""), errEmptyAnswer, []string{"empty answer", "stop length"}},
		{"refused", openAIReply("", "stop", "I will not list these"), errRefused, []string{"declined", "I will not list these"}},
		{"filtered", openAIReply("", "content_filter", ""), errRefused, []string{"declined", "stop content_filter"}},
		{"ollama", map[string]any{"message": map[string]any{"content": "nope"}, "done_reason": "length"}, errBadAnswer, []string{"stop length", "nope"}},
	} {
		l := rawServer(t, 200, c.body)
		_, err := l.AskJSON(ctx, "s", "u")
		if !errors.Is(err, c.is) {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q lacks %q", c.name, err, w)
			}
		}
		if s := err.Error(); strings.ContainsAny(s, "\n\r") || strings.Contains(s, "sk-secret-123") || len([]rune(s)) > 320 {
			t.Errorf("%s: not one short line without the key: %q", c.name, s)
		}
		if k, _ := ErrorInfo(err); k != ErrAnswer || !BatchFault(err) || ErrorModel(err) != "small-one" {
			t.Errorf("%s: kind %s batch %v model %q", c.name, k, BatchFault(err), ErrorModel(err))
		}
	}
}

func TestBatchFault(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err  error
		want bool
	}{
		{errBadAnswer, true},
		{errEmptyAnswer, true},
		{errRefused, true},
		{httpStatusErr{code: 413}, true},
		{httpStatusErr{code: 400, text: "llm: 400 the response was filtered: content_filter"}, true},
		{httpStatusErr{code: 400, text: "llm: 400 prompt is too long: 300000 tokens"}, true},
		{httpStatusErr{code: 400, text: "llm: 400 your credit balance is too low"}, false},
		{httpStatusErr{code: 401}, false},
		{httpStatusErr{code: 429}, false},
		{httpStatusErr{code: 503}, false},
		{errNoKey, false},
		{ErrChainEmpty, false},
		{context.DeadlineExceeded, false},
		{errors.New("x"), false},
		{nil, false},
	} {
		if got := BatchFault(c.err); got != c.want {
			t.Errorf("BatchFault(%v) = %v", c.err, got)
		}
	}
}

// The failures of the provider name the model too.
func TestErrorModelOfAProviderFailure(t *testing.T) {
	t.Parallel()
	l := rawServer(t, 503, map[string]any{"error": "down for sk-secret-123"})
	_, err := l.AskJSON(context.Background(), "s", "u")
	if k, code := ErrorInfo(err); k != ErrHTTP || code != 503 || ErrorModel(err) != "small-one" || strings.Contains(err.Error(), "sk-secret-123") {
		t.Errorf("%v: %s %d %q", err, k, code, ErrorModel(err))
	}
}

// A model of the list answered badly and the next one is down: the call
// says the answer was bad (the question is at fault, not the provider).
func TestChainPrefersTheBadAnswer(t *testing.T) {
	t.Parallel()
	bad, _ := chainServer(t, 200, "sorry", 0)
	down, _ := chainServer(t, 503, "", 0)
	var reported []string
	head := &LLM{Chain: &Chain{Members: []ChainMember{{ID: "a", LLM: bad}, {ID: "b", LLM: down}},
		Report: func(id string, _ time.Duration, err error) {
			k, _ := ErrorInfo(err)
			reported = append(reported, id+":"+k)
		}}}
	if _, err := head.AskJSON(context.Background(), "s", "u"); !errors.Is(err, errBadAnswer) {
		t.Fatalf("got %v", err)
	}
	if strings.Join(reported, " ") != "a:answer b:http" {
		t.Errorf("reported %v", reported)
	}
}

// Anthropic's stop_reason is carried too.
func TestAnthropicAnswerErrorStopReason(t *testing.T) {
	t.Parallel()
	for reply, want := range map[string]struct {
		stop string
		is   error
	}{
		`{"id":"m","type":"message","role":"assistant","model":"m","stop_reason":"max_tokens","content":[{"type":"text","text":"{\"1\":{"}],"usage":{"input_tokens":1,"output_tokens":1}}`: {"stop max_tokens", errBadAnswer},
		`{"id":"m","type":"message","role":"assistant","model":"m","stop_reason":"refusal","content":[],"usage":{"input_tokens":1,"output_tokens":0}}`:                                     {"stop refusal", errRefused},
	} {
		l := anthropicLLM(anthropicServer(t, reply, nil), "sk-test")
		_, err := l.AskJSON(context.Background(), "s", "u")
		if !errors.Is(err, want.is) || !strings.Contains(err.Error(), want.stop) {
			t.Errorf("%v, want %v with %q", err, want.is, want.stop)
		}
	}
}
