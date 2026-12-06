package main

import (
	"testing"

	"github.com/antresol-app/antresol/internal/addons"
)

func TestNotifyTopicsOf(t *testing.T) {
	topic := []addons.NotifyTopic{{Topic: "news", Title: addons.Text{RU: "Новости", EN: "News"}, Audience: "adults"},
		{Topic: "mine", Audience: "adults", Personal: true}}
	list := []addons.Installed{
		{ID: "dl", Enabled: true, Manifest: addons.Manifest{Permissions: []string{"events", "notify"}, Notify: topic}},
		{ID: "mute", Enabled: true, Manifest: addons.Manifest{Permissions: []string{"events"}, Notify: topic}}, // cannot post
		{ID: "off", Enabled: false, Manifest: addons.Manifest{Permissions: []string{"notify"}, Notify: topic}},
	}
	got := notifyTopicsOf(list)
	if len(got) != 2 || got[0].Addon != "dl" || got[0].Topic != "news" || got[0].Audience != "adults" || got[0].Title["en"] != "News" || got[0].Personal {
		t.Fatalf("%+v", got)
	}
	if got[1].Topic != "mine" || !got[1].Personal {
		t.Fatalf("a personal topic lost its flag: %+v", got[1])
	}
}
