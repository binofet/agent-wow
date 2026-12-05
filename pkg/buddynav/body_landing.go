package buddynav

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"time"

	"github.com/o0olele/detour-go/detour"
)

// Wrath caps falling speed after the initial constant-gravity phase.
const normalTerminalVelocity = 60.148003
const bodyWaterReportInterval = 100 * time.Millisecond

// A moving body traverses at most one verified horizontal route. Gravity is
// checked continuously in sub-yard chords, independently of report cadence.
func BodyLandingSampleLimit(speed float64) int {
	if speed == 0 {
		// With forward released only vertical map extent and terminal speed
		// bound elapsed time. No horizontal route limit caps a vertical fall.
		return 12 + int(math.Ceil((2*worldVerticalLimit/normalTerminalVelocity+(normalTerminalVelocity+BodyJumpVelocity)/BodyGravity)/bodyWaterReportInterval.Seconds()))
	}
	if speed < .1 || speed > 14 || math.IsNaN(speed) {
		return 0
	}
	return 12 + int(math.Ceil(MaxRouteLength/speed/bodyWaterReportInterval.Seconds()))
}

// BodyFlightInRange validates the same spatial envelope on timed movement
// reports, including forward walk-offs with zero initial vertical speed.
func BodyFlightInRange(elapsed time.Duration, speed, initial float64) bool {
	t := elapsed.Seconds()
	return t >= 0 && speed*t <= MaxRouteLength+.01 && math.Abs(bodyElevation(t, initial)) <= 2*worldVerticalLimit+.01
}

func bodyElevation(seconds, initial float64) float64 {
	accelerating := math.Max(0, math.Min(seconds, (normalTerminalVelocity+initial)/BodyGravity))
	return initial*accelerating - BodyGravity*accelerating*accelerating/2 - normalTerminalVelocity*(seconds-accelerating)
}

// Find the first contact as the body falls along its actual horizontal momentum.
// Geometry bounds the work. The ordinary short-hop horizon is not a landing.
func traceBodyLanding(ctx context.Context, points []BodyMotionSample, bearing, speed, initial float64, floor bodyFloor, clear bodyClear, water bodyWater) ([]BodyMotionSample, error) {
	return traceBodyFall(ctx, points, bearing, speed, initial, 0, false, floor, clear, water)
}

func traceBodyFall(ctx context.Context, points []BodyMotionSample, bearing, speed, initial float64, age time.Duration, settling bool, floor bodyFloor, clear bodyClear, water bodyWater) ([]BodyMotionSample, error) {
	return traceBodyFallWithHorizontalStop(ctx, points, bearing, speed, initial, age, settling, floor, clear, water, nil)
}

func traceBodyFallWithHorizontalStop(ctx context.Context, points []BodyMotionSample, bearing, speed, initial float64, age time.Duration, settling bool, floor bodyFloor, clear bodyClear, water bodyWater, stop *knockbackHorizontalStop) ([]BodyMotionSample, error) {
	takeoff := points[len(points)-1]
	offset := age.Seconds()
	startHeight := bodyElevation(offset, initial)
	dx, dy := speed*math.Cos(bearing), speed*math.Sin(bearing)
	pose := func(t float64) Point {
		horizontalAge := t
		if stop != nil && stop.stopped {
			horizontalAge = min(horizontalAge, stop.at.Seconds())
		}
		return Point{takeoff.Point.X + float32(dx*horizontalAge), takeoff.Point.Y + float32(dy*horizontalAge), takeoff.Point.Z + float32(bodyElevation(offset+t, initial)-startHeight)}
	}
	// Gravity and forced impulses measure support across the foot circle.
	support := floor
	if settling {
		support = bodyFootprintFloor(floor)
	}
	previous := takeoff.Point
	up := math.Max(0, initial-BodyGravity*offset)
	ceiling := takeoff.Point.Z + float32(up*up/(2*BodyGravity)) + .025
	for t := 0.; ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Keep checks within a yard even at terminal velocity. Do not jump
		// between a high ledge and a floor or water layer below it.
		vz := math.Max(-normalTerminalVelocity, initial-BodyGravity*(offset+t))
		step := math.Min(.1, 1/math.Hypot(speed, math.Abs(vz)+BodyGravity*.1))
		next := t + step
		q := pose(next)
		if !worldPoint(q) || horizontalDistance(takeoff.Point, q) > MaxRouteLength {
			return nil, errors.New("no solid or swimmable landing in the verified map corridor")
		}
		// Query up from the lower endpoint to the preceding feet. Taking
		// the highest surface preserves platforms above pools and rooms below them.
		contact := func(p Point) (float32, bool, bool, error) {
			top := max(previous.Z, p.Z) + .025
			h, solid, err := support(p, top-p.Z, .025)
			if err != nil {
				return 0, false, false, err
			}
			if !solid && ceiling > top {
				// Classify each candidate at the XY that measured it, including
				// the same foot offset on the preceding sample. An off-centre
				// roof can miss the centre ray entirely.
				h, solid, err = highestBodyFloor(p, settling, func(probe Point) (float32, bool, error) {
					prior := previous
					prior.X += probe.X - p.X
					prior.Y += probe.Y - p.Y
					return risingBodyTerrain(prior, probe, top, ceiling, floor, clear)
				})
				if err != nil {
					return 0, false, false, err
				}
			}
			w, wet, err := water(p, top+swimImmersion, p.Z-.025+swimImmersion)
			if err != nil {
				return 0, false, false, err
			}
			if wet && (!solid || w > h) {
				return w, true, true, nil
			}
			return h, false, solid, nil
		}
		h, wet, hit, err := contact(q)
		if err != nil {
			return nil, err
		}
		landed := hit && q.Z <= h && q.Z < previous.Z
		if hit && !wet && q.Z < h && q.Z >= previous.Z {
			return nil, errors.New("body hits solid terrain during ascent")
		}
		if landed {
			// Localize the crossing in time and XY, including a sloping floor.
			lo, hi := t, next
			for i := 0; i < 12; i++ {
				mid := (lo + hi) / 2
				m := pose(mid)
				level, swimming, measured, err := contact(m)
				if err != nil {
					return nil, err
				}
				if measured && m.Z <= level {
					hi, h, wet = mid, level, swimming
				} else {
					lo = mid
				}
			}
			next, q = hi, pose(hi)
			if math.Abs(float64(q.Z-h)) > .05 {
				return nil, errors.New("body meets a steep solid face before its landing")
			}
			q.Z = h
		}
		if err := clearBodyMotionSegment(previous, q, bearing, clear); err != nil {
			if stop != nil && !stop.stopped && speed > 0 && errors.Is(err, errBodyCollision) {
				// Localize the first blocked swept body chord, then round DOWN to
				// the physical millisecond clock. No point is pushed through the wall.
				lo, hi := t, next
				for n := 0; n < 16; n++ {
					mid := (lo + hi) / 2
					check := clearBodyMotionSegment(previous, pose(mid), bearing, clear)
					if check == nil {
						lo = mid
					} else if errors.Is(check, errBodyCollision) {
						hi = mid
					} else {
						return nil, check
					}
				}
				// The earliest measured face must be a horizontal obstruction.
				// A roof underside cannot acquire wall credit from a later nearby face.
				if stop.wall == nil {
					return nil, err
				}
				wall, classifyErr := stop.wall(previous, pose(hi), bearing)
				if classifyErr != nil {
					return nil, classifyErr
				}
				if !wall {
					return nil, err
				}
				at := time.Duration(lo * float64(time.Second)).Truncate(time.Millisecond)
				stop.at, stop.stopped = at, true
				// The entire plan is measured before any continuation is written.
				// Remove an unreported sub-millisecond sample beyond the clipped point.
				for len(points) > 1 && points[len(points)-1].At > takeoff.At+at {
					points = points[:len(points)-1]
				}
				previous, t = pose(at.Seconds()), at.Seconds()
				if takeoff.At+at > points[len(points)-1].At {
					points = append(points, BodyMotionSample{At: takeoff.At + at, Point: previous, Settling: settling, FallTime: age + at})
				}
				continue
			}
			return nil, fmt.Errorf("body landing corridor at %gs: %v to %v: %w", next, previous, q, err)
		}
		elapsed := time.Duration(next * float64(time.Second))
		if landed && !wet && !settling && elapsed > BodyMotionHorizon {
			return nil, fmt.Errorf("first contact is solid ground outside the short landing envelope at %v", q)
		}
		if landed || takeoff.At+elapsed-points[len(points)-1].At >= bodyWaterReportInterval {
			points = append(points, BodyMotionSample{At: takeoff.At + elapsed, Point: q, Settling: settling, FallTime: age + elapsed, Swimming: landed && wet})
		}
		if landed {
			return points, nil
		}
		previous, t = q, next
	}
}

// Rising MAP terrain can pass above both feet between samples. A VMAP
// overhang has a measurable face and remains subject to the swept body rays.
func risingBodyTerrain(previous, p Point, top, ceiling float32, floor bodyFloor, clear bodyClear) (float32, bool, error) {
	for layer, n := ceiling, 0; layer > top; n++ {
		if n >= maxGroundCandidates {
			return 0, false, errors.New("overlapping landing surfaces exceed the bounded query")
		}
		upper, above, err := floor(p, layer-p.Z, .025)
		if err != nil || !above || upper <= top {
			return 0, false, err
		}
		low, high := p, p
		low.Z, high.Z = upper-.05, upper+.05
		open, err := clear(low, high)
		if err != nil {
			return 0, false, err
		}
		if !open {
			layer = upper - .025
			continue
		}
		priorHeight, overhead, err := floor(previous, layer-previous.Z, .025)
		if err != nil {
			return 0, false, err
		}
		if !overhead || priorHeight <= previous.Z+.025 {
			return upper, true, nil
		}
		layer = min(priorHeight, upper) - .025
	}
	return 0, false, nil
}

// An impulse which never emerges from a deep pool cannot turn an underwater
// lakebed into a dry landing. Check the water column at the actual endpoint;
// a solid roof can separate the body from an unrelated pool overhead.
func verifyDryImpulseContact(q Point, water bodyWater, clear bodyClear) error {
	low := q
	low.Z += swimBodyRayHeight
	top := float32(worldVerticalLimit)
	for layer := 0; layer < maxGroundCandidates; layer++ {
		surface, found, err := water(q, top, q.Z+swimImmersion+.025)
		if err != nil || !found {
			return err
		}
		high := q
		high.Z = surface + swimBodyRayHeight
		open, err := clear(high, low)
		if err != nil {
			return err
		}
		if open {
			return errors.New("submerged impulse did not make an airborne water entry or dry contact")
		}
		top = surface + swimImmersion - .025
	}
	return errors.New("overlapping liquid layers exceed the impulse contact query")
}

// VerifyDryGroundContacts checks the liquid column over measured static
// footsteps. A submerged lakebed is solid but cannot support a dry walk.
func VerifyDryGroundContacts(ctx context.Context, dir string, mapID uint32, steps []BodyMotionSample) error {
	if len(steps) == 0 {
		return errors.New("dry ground check requires measured footsteps")
	}
	w, err := newMapWindow(mapID, steps[0].Point, steps[len(steps)-1].Point)
	if err != nil {
		return err
	}
	dir, err = mapDataDirectory(dir)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-currentMapPlanners.gate:
	}
	defer func() { currentMapPlanners.gate <- struct{}{} }()
	p, err := cachedMapPlannerMode(ctx, dir, w, true)
	if err != nil {
		return err
	}
	water := func(q Point, top, bottom float32) (float32, bool, error) {
		return p.deepWaterBetween(ctx, q, top, bottom)
	}
	clear := func(a, b Point) (bool, error) { return p.floors.lineOfSight(ctx, a, b) }
	for _, step := range steps {
		if err := verifyDryImpulseContact(step.Point, water, clear); err != nil {
			return err
		}
	}
	return nil
}

// Lower pools can overlap an entirely separate shallow upper layer at the
// same XY. Inspect only the swept band, using the exact water polygon and
// the same floor/depth rules as the normal swim planner.
func (p *planner) deepWaterBetween(ctx context.Context, q Point, top, bottom float32) (float32, bool, error) {
	if top < bottom {
		return 0, false, nil
	}
	if !p.floors.window.contains(q) {
		return 0, false, errors.New("water landing leaves the verified map window")
	}
	// A deck's body query deliberately needs no ground corridor. Water
	// contact still needs the installed liquid polygons, loaded only when
	// the physical sweep actually reaches a possible liquid layer.
	if p.query == nil {
		w := p.floors.window
		mesh, err := loadMeshTiles(ctx, filepath.Join(filepath.Dir(p.floors.dir), "mmaps"), p.mapID, w.meshTiles(), maxMapMeshBytes)
		if err != nil {
			return 0, false, fmt.Errorf("water contact navigation unavailable: %w", err)
		}
		query := detour.DtAllocNavMeshQuery()
		if st := query.Init(mesh, 4096); detour.DtStatusFailed(st) {
			return 0, false, errors.New("initialize water contact query failed")
		}
		p.mesh, p.query = mesh, query
	}
	mid := q
	mid.Z = (top + bottom) / 2
	v, ext := recast(mid), [3]float32{.02, (top-bottom)/2 + .02, .02}
	var refs [maxGroundCandidates]detour.DtPolyRef
	var count int
	st := p.query.QueryPolygons(v[:], ext[:], p.filter, refs[:], &count, len(refs))
	if detour.DtStatusFailed(st) || st&detour.DT_BUFFER_TOO_SMALL != 0 || count < 0 || count > len(refs) {
		return 0, false, errors.New("water landing polygon query is incomplete")
	}
	var surface float32
	found := false
	for _, ref := range refs[:count] {
		var flags uint16
		if detour.DtStatusFailed(p.mesh.GetPolyFlags(ref, &flags)) || !walkSurfaceFlags(flags) || flags&8 == 0 {
			continue
		}
		h, err := p.groundHeightAt(ref, q)
		if err != nil || h < bottom || h > top || found && h <= surface {
			continue
		}
		terrain, known, err := p.terrain(q)
		if err != nil {
			return 0, false, err
		}
		if !known {
			terrain = float32(math.NaN())
		}
		bed, err := p.floor(ctx, q, h, terrain)
		if err != nil && !errors.Is(err, errNoPhysicalFloor) {
			return 0, false, err
		}
		if errors.Is(err, errNoPhysicalFloor) || h-bed > MaxWadingDepth {
			surface, found = h, true
		}
	}
	return surface - swimImmersion, found, nil
}
