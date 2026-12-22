package api

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

// captureSlog sends the default logger to a buffer for the test.
func captureSlog(t *testing.T) *syncBuf {
	t.Helper()
	buf := &syncBuf{}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return buf
}

const diagIOS = `{"platform":"ios","in":"MicrophoneBuiltIn","out":"BluetoothA2DPOutput","mode":"Default","vp":"off",` +
	`"cand":"host","proto":"udp","echoIn":true,"echoOn":false,"engOutRate":48000,"engInRate":24000,"erl":-3.5,"erle":12,"rate":48000,"ioMs":5.3,"inLatMs":10.2,"outLatMs":182.4,"rttMs":12.6,` +
	`"outPackets":2500,"outRttMs":14,"voices":[{"jbMs":2010.4,"jbTargetMs":40,"e2eMs":2150,"lost":0,"concealed":120,"samples":480000,"emitted":480000}]}`

func TestTogetherDiagLogsOneLine(t *testing.T) {
	e := newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	mama, mamaC := e.adult("Мама")
	papa, papaC := e.adult("Дядя")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	togetherNow = func() time.Time { return now }
	t.Cleanup(func() { togetherNow = time.Now })
	logs := captureSlog(t)
	path := "/api/me/together/" + itoa(s.ID) + "/diag"

	if w := e.do("POST", path, diagIOS, mamaC); w.Code != 204 {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}
	line := logs.String()
	for _, want := range []string{
		`msg="together diag"`, "session=" + itoa(s.ID), "user=" + itoa(mama.ID), "platform=ios",
		"in=MicrophoneBuiltIn", "out=BluetoothA2DPOutput", "mode=Default", "rate=48000", "eng_out=48000", "eng_in=24000", "io_ms=5", "in_lat_ms=10",
		"out_lat_ms=182", "echo_in=true", "echo_on=false", "erl=-4", "erle=12", "vp=off", "cand=host", "proto=udp", "rtt_ms=13", "out_pkts=2500", "out_rtt_ms=14",
		`voices="jb=2010/40 po=- e2e=2150 lost=0 conc=120/480000 emit=480000"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("no %q in %s", want, line)
		}
	}
	if strings.Contains(line, "Мама") || strings.Count(line, "\n") != 1 {
		t.Errorf("a name or more than one line: %s", line)
	}

	// once per few seconds per profile and session
	if w := e.do("POST", path, diagIOS, mamaC); w.Code != 429 {
		t.Fatalf("too soon: %d %s", w.Code, w.Body)
	}
	now = now.Add(togetherDiagEvery)
	if w := e.do("POST", path, diagIOS, mamaC); w.Code != 204 {
		t.Fatalf("after the wait: %d %s", w.Code, w.Body)
	}

	// an asked one that has not come in, and a stranger, report nothing
	if w := e.do("POST", path, diagIOS, papaC); w.Code != 403 {
		t.Fatalf("invited, not joined: %d %s", w.Code, w.Body)
	}
	_, strangerC := e.adult("Чужой")
	if w := e.do("POST", path, diagIOS, strangerC); w.Code != 404 {
		t.Fatalf("a stranger: %d %s", w.Code, w.Body)
	}
	e.join(papaC, s.ID, 200)
	if w := e.do("POST", path, `{"platform":"web","voices":[{"jbMs":30,"playoutMs":60}]}`, papaC); w.Code != 204 {
		t.Fatalf("a web report with little in it: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(logs.String(), `platform=web in=- out=-`) {
		t.Errorf("absent fields: %s", logs.String())
	}
}

func TestTogetherDiagRefusesBadReports(t *testing.T) {
	e := newTogetherEnv(t)
	film, _ := e.movie("Шрек", "6+", "0123456789abcdef")
	_, mamaC := e.adult("Мама")
	papa, _ := e.adult("Дядя")
	s, _ := e.create(mamaC, film, idsOf(papa), 201)
	logs := captureSlog(t)
	path := "/api/me/together/" + itoa(s.ID) + "/diag"
	for name, body := range map[string]string{
		"no platform":       `{"in":"x"}`,
		"other platform":    `{"platform":"tv"}`,
		"a name in a port":  `{"platform":"ios","out":"Мамины AirPods"}`,
		"a long word":       `{"platform":"ios","mode":"` + strings.Repeat("a", 41) + `"}`,
		"negative latency":  `{"platform":"ios","outLatMs":-1}`,
		"huge rtt":          `{"platform":"web","rttMs":1e9}`,
		"huge erle":         `{"platform":"web","erle":1000}`,
		"too many voices":   `{"platform":"web","voices":[{},{},{},{}]}`,
		"negative jb":       `{"platform":"web","voices":[{"jbMs":-5}]}`,
		"a string number":   `{"platform":"web","rate":"48000"}`,
		"not json":          `platform=web`,
		"trailing data":     `{"platform":"web"} {}`,
		"over the size cap": `{"platform":"web","in":"` + strings.Repeat(" ", togetherDiagMaxBody) + `"}`,
	} {
		w := e.do("POST", path, body, mamaC)
		if w.Code != 400 && w.Code != 413 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if strings.Contains(logs.String(), "together diag") {
		t.Errorf("a bad report was logged: %s", logs.String())
	}
}

func TestTogetherDiagLimitForgetsOld(t *testing.T) {
	t.Parallel()
	var l togetherDiagLimit
	now := time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)
	for i := range togetherDiagKeep {
		if !l.allow(int64(i), 1, now) {
			t.Fatalf("session %d refused", i)
		}
	}
	// full of fresh ones: a new one waits
	if l.allow(9999, 1, now) {
		t.Fatal("a new key over the cap was let in")
	}
	// later the old ones are let go
	if !l.allow(9999, 1, now.Add(togetherDiagEvery)) || len(l.last) != 1 {
		t.Fatalf("old keys kept: %d", len(l.last))
	}
}
