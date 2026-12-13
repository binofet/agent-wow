package buddyactions

import (
	"context"
	"strings"
	"sync"

	"github.com/agent-wow/agent-wow/pkg/buddynav"
)

// routeFacts collects, for one planning call, the fallbacks the returned route
// depends on. They are observations for Lua and the operator: Go neither
// refuses nor retries because of them.
type routeFacts struct {
	mu      sync.Mutex
	rows    []string
	refused string
}

type routeFactsKey struct{}

func withRouteFacts(ctx context.Context) (context.Context, *routeFacts) {
	facts := &routeFacts{}
	return context.WithValue(ctx, routeFactsKey{}, facts), facts
}

// planWithRouteFacts runs one buddynav plan and files its report with the
// caller's collector, when there is one.
func planWithRouteFacts(ctx context.Context, plan func(context.Context) ([]buddynav.Point, error)) ([]buddynav.Point, error) {
	report := &buddynav.RouteReport{}
	points, err := plan(buddynav.WithRouteReport(ctx, report))
	facts, _ := ctx.Value(routeFactsKey{}).(*routeFacts)
	if facts != nil && len(points) != 0 && len(report.Fallbacks) != 0 {
		facts.mu.Lock()
		facts.refused = report.Refused
		for _, f := range report.Fallbacks {
			if len(facts.rows) < 4 {
				facts.rows = append(facts.rows, f.String())
			}
		}
		facts.mu.Unlock()
	}
	return points, err
}

func (f *routeFacts) adjusted() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.rows) != 0
}

// label keeps the ordinary reason for a fully verified route and otherwise
// names each fallback and the verification failure it replaced.
func (f *routeFacts) label(verified string) string {
	if !f.adjusted() {
		return verified
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	text := "client_navmesh_route_adjusted: " + strings.Join(f.rows, "; ")
	if f.refused != "" {
		text += "; verification refused: " + f.refused
	}
	return boundedPolicyDiagnostic(text, 480)
}
