package iptv

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// The AI caches are read without their lock (Visible, Variants) while a
// background round writes them: under -race a write into a map already
// handed out fails here.
func TestAICachesReadWhileWritten(t *testing.T) {
	t.Parallel()
	e := newSvcEnv(t)
	ctx := context.Background()
	// loaded, with an answer each to read
	if _, err := e.svc.aiInfo(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.variantAnswers(ctx); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			ai, err := e.svc.aiInfo(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			vs, err := e.svc.variantAnswers(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			for range ai {
			}
			for range vs {
			}
		}
	}()
	for i := range 20 {
		k := fmt.Sprint(i)
		if err := e.svc.storeAI(ctx, map[string]AIInfo{k: {Lang: "ru"}}); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.storeVariants(ctx, map[string][]variantVerdict{k: {}}, "m"); err != nil {
			t.Fatal(err)
		}
		if err := e.svc.pruneVariants(ctx, map[string]bool{k: true}); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	ai, _ := e.svc.aiInfo(ctx)
	vs, _ := e.svc.variantAnswers(ctx)
	if len(ai) != 20 || len(vs) != 1 {
		t.Errorf("cached: %d categories, %d variant answers", len(ai), len(vs))
	}
}
