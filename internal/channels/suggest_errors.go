package channels

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// errRefused: the model declined the question.
var errRefused = errors.New("llm: the model declined the request")

// answerQuote: how much of an unusable answer an error quotes.
const answerQuote = 200

// AnswerError: the model was reached and answered, but not usably. Its text
// is one line that says which model, why it stopped and how the answer
// began; errors.Is finds the reason (not JSON, empty, declined).
type AnswerError struct {
	Model string
	// Stop: the provider's word on why the answer ended (Anthropic's
	// stop_reason, OpenAI's finish_reason, Ollama's done_reason; "" unknown).
	Stop string
	// Answer: the start of the answer, or of the refusal's words.
	Answer string
	why    error
}

func (e *AnswerError) Error() string {
	s := e.why.Error() + " (model " + e.Model
	if e.Stop != "" {
		s += ", stop " + e.Stop
	}
	s += ")"
	if e.Answer != "" {
		s += ": " + strconv.Quote(e.Answer)
	}
	return s
}

func (e *AnswerError) Unwrap() error { return e.why }

// Brief is the reason without the model and the answer's text, for a page
// (those are for the log).
func (e *AnswerError) Brief() string {
	if e.Stop == "" {
		return e.why.Error()
	}
	return e.why.Error() + " (stop " + e.Stop + ")"
}

func (l *LLM) answerError(why error, stop, answer string) *AnswerError {
	return &AnswerError{Model: l.Model, Stop: stop, Answer: clipRunes(strings.TrimSpace(l.redact(answer)), answerQuote, "…"), why: why}
}

// Unusable is the error of an answer that is JSON and still not what was
// asked (a refusal worded as an object, another shape).
func (l *LLM) Unusable(answer string) error { return l.answerError(errBadAnswer, "", answer) }

// redact takes the key out of a text that goes into a log.
func (l *LLM) redact(s string) string {
	if len(l.Key) < 4 {
		return s
	}
	return strings.ReplaceAll(s, l.Key, "***")
}

// modelError names the model of a provider's failure; the text stays.
type modelError struct {
	model string
	err   error
}

func (e *modelError) Error() string { return e.err.Error() }
func (e *modelError) Unwrap() error { return e.err }

// ErrorModel is the model a failure came from ("" unknown).
func ErrorModel(err error) string {
	var a *AnswerError
	if errors.As(err, &a) {
		return a.Model
	}
	var m *modelError
	if errors.As(err, &m) {
		return m.model
	}
	return ""
}

// answerJSON: an answer that is meant to be a JSON object but is not is a
// failure another model, or another question, may fix.
func (l *LLM) answerJSON(out, stop string) error {
	if strings.TrimSpace(out) == "" {
		return l.answerError(errEmptyAnswer, stop, "")
	}
	if !json.Valid([]byte(jsonPart(out))) {
		return l.answerError(errBadAnswer, stop, out)
	}
	return nil
}

// tooMuchOrFiltered: words a 400 or 422 has when the question itself is at
// fault: a content filter, or more text than the model takes.
var tooMuchOrFiltered = []string{"content_filter", "content_policy", "content management policy", "context_length", "maximum context", "prompt is too long"}

// BatchFault says that the model was there and could not answer this very
// question — a bad or empty answer, a refusal, a question too long or
// filtered — so a smaller or another one may fare better. Any other failure
// is the provider's (the network, the key, a limit, no model).
func BatchFault(err error) bool {
	kind, code := ErrorInfo(err)
	switch {
	case kind == ErrAnswer, kind == ErrHTTP && code == 413:
		return true
	case kind == ErrHTTP && (code == 400 || code == 422):
		s := strings.ToLower(err.Error())
		for _, w := range tooMuchOrFiltered {
			if strings.Contains(s, w) {
				return true
			}
		}
	}
	return false
}
