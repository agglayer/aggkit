package bridgetracker

import (
	"context"

	"github.com/agglayer/aggkit/aggkit/bridgetracker/domain"
	aggkitcommon "github.com/agglayer/aggkit/aggkit/common"
)

// SampleMetricsOnce runs a single metrics sampling pass, for tests in package bridgetracker_test
// (which can import the mocks without an import cycle)
func SampleMetricsOnce(
	logger aggkitcommon.Logger, store domain.SupervisedStore, activity domain.ActivityRegistry,
) {
	(&metricsSampler{logger: logger, supervised: store, activity: activity}).sample()
}

// TickOnce runs a single engine resolution round over the supervised list, for tests in package
// bridgetracker_test (e.g. the engine over the SQLite registry, which imports this package)
func TickOnce(ctx context.Context, engine *Engine) {
	engine.tick(ctx)
}
