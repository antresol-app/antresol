package config

import (
	"path/filepath"
	"testing"
	"time"
)

func TestTranscodeDir(t *testing.T) {
	t.Setenv("VAULT_DATA_DIR", "/config")
	t.Setenv("VAULT_MEDIA_ROOT", "/srv/media")
	t.Setenv("VAULT_TRANSCODE_DIR", "")
	t.Setenv("VAULT_TRANSCODE_MAX_BYTES", "")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.TranscodeDir != filepath.Join("/config", "hls") || c.TranscodeMaxBytes != 20<<30 {
		t.Fatalf("defaults %q %d", c.TranscodeDir, c.TranscodeMaxBytes)
	}
	// On the media disk: relative paths are under the media root like the others.
	t.Setenv("VAULT_TRANSCODE_DIR", "tmp/vault-hls")
	t.Setenv("VAULT_TRANSCODE_MAX_BYTES", "1073741824")
	if c, err = Load(); err != nil || c.TranscodeDir != "/srv/media/tmp/vault-hls" || c.TranscodeMaxBytes != 1<<30 {
		t.Fatalf("%q %d %v", c.TranscodeDir, c.TranscodeMaxBytes, err)
	}
	t.Setenv("VAULT_TRANSCODE_DIR", "/srv/hls")
	if c, _ = Load(); c.TranscodeDir != "/srv/hls" {
		t.Fatalf("abs %q", c.TranscodeDir)
	}
	t.Setenv("VAULT_TRANSCODE_MAX_BYTES", "lots")
	if _, err := Load(); err == nil {
		t.Fatal("bad VAULT_TRANSCODE_MAX_BYTES accepted")
	}
}

func TestDeviceCopyDir(t *testing.T) {
	t.Setenv("VAULT_DATA_DIR", "/config")
	t.Setenv("VAULT_MEDIA_ROOT", "/srv/media")
	t.Setenv("VAULT_TRANSCODE_DIR", "tmp/vault-hls")
	t.Setenv("VAULT_DEVICE_COPY_DIR", "")
	t.Setenv("VAULT_DEVICE_COPY_MAX_BYTES", "")
	c, err := Load()
	if err != nil || c.DeviceCopyDir != "/srv/media/tmp/vault-hls/device" || c.DeviceCopyMaxBytes != 50<<30 {
		t.Fatalf("defaults %q %d %v", c.DeviceCopyDir, c.DeviceCopyMaxBytes, err)
	}
	t.Setenv("VAULT_DEVICE_COPY_DIR", "tmp/vault-device")
	t.Setenv("VAULT_DEVICE_COPY_MAX_BYTES", "1073741824")
	if c, err = Load(); err != nil || c.DeviceCopyDir != "/srv/media/tmp/vault-device" || c.DeviceCopyMaxBytes != 1<<30 {
		t.Fatalf("%q %d %v", c.DeviceCopyDir, c.DeviceCopyMaxBytes, err)
	}
	t.Setenv("VAULT_DEVICE_COPY_DIR", "/srv/device")
	if c, _ = Load(); c.DeviceCopyDir != "/srv/device" {
		t.Fatalf("abs %q", c.DeviceCopyDir)
	}
	t.Setenv("VAULT_DEVICE_COPY_MAX_BYTES", "lots")
	if _, err := Load(); err == nil {
		t.Fatal("bad VAULT_DEVICE_COPY_MAX_BYTES accepted")
	}
}

func TestDeviceCopyMaxAge(t *testing.T) {
	t.Setenv("VAULT_DATA_DIR", "/config")
	t.Setenv("VAULT_MEDIA_ROOT", "/srv/media")
	for env, want := range map[string]time.Duration{"": 7 * 24 * time.Hour, "30": 30 * 24 * time.Hour, "0": 0} {
		t.Setenv("VAULT_DEVICE_COPY_MAX_AGE", env)
		if c, err := Load(); err != nil || c.DeviceCopyMaxAge != want {
			t.Fatalf("%q: %v %v", env, c.DeviceCopyMaxAge, err)
		}
	}
	for _, bad := range []string{"week", "-1", "1.5", "99999999"} {
		t.Setenv("VAULT_DEVICE_COPY_MAX_AGE", bad)
		if _, err := Load(); err == nil {
			t.Fatalf("VAULT_DEVICE_COPY_MAX_AGE=%q accepted", bad)
		}
	}
}

func TestCleanedAudioDir(t *testing.T) {
	t.Setenv("VAULT_DATA_DIR", "/config")
	t.Setenv("VAULT_MEDIA_ROOT", "/srv/media")
	for v, want := range map[string]string{
		"":             filepath.Join("/config", "audio"),
		"antresol/cln": "/srv/media/antresol/cln",
		"/srv/cln":     "/srv/cln",
	} {
		t.Setenv("VAULT_CLEANED_AUDIO_DIR", v)
		if c, err := Load(); err != nil || c.CleanedAudioDir != want {
			t.Errorf("%q: %q %v, want %q", v, c.CleanedAudioDir, err, want)
		}
	}
}
