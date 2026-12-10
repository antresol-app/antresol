package main

import (
	"context"

	"github.com/antresol-app/antresol/internal/addons"
	"github.com/antresol-app/antresol/internal/optimize"
)

// optimizeReleaser is the addons' FileReleaser as the media optimizer asks
// it (optimize.Releaser).
type optimizeReleaser struct{ r *addons.FileReleaser }

func (o optimizeReleaser) Releasable(ctx context.Context, files map[int64]string) (map[int64]bool, error) {
	return o.r.Releasable(ctx, files)
}

func (o optimizeReleaser) Release(ctx context.Context, files map[int64]string) (map[int64]optimize.ReleaseRefusal, error) {
	got, err := o.r.Release(ctx, files)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]optimize.ReleaseRefusal, len(got))
	for id, why := range got {
		out[id] = optimize.ReleaseRefusal{Code: why.Code, Error: why.Error}
	}
	return out, nil
}
