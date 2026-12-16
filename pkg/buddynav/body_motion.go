package buddynav

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

// Normal client jump/fall physics. MovementInfo carries initial vertical speed,
// direction and horizontal speed; it never grants flight or a teleport.
// https://github.com/azerothcore/azerothcore-wotlk/blob/master/src/server/game/Movement/Spline/MovementUtil.cpp
const BodyJumpVelocity = 7.955547
const BodyGravity = 19.29110527038574

// The ordinary body-input flight envelope also bounds gravity settling. Its
// maximum support search is derived from gravity, rather than a scene Z or
// an unrelated distance cap. The owned action has a longer finite deadline.
const BodyMotionHorizon = 1100 * time.Millisecond

// A regular forward input can change support by this much at a ground sample.
const bodyGroundStep = .5

// A regular forward input may walk down off a lip this high. The realm's own
// navmesh treats a one-yard change as walkable, and the floor search below
// already reaches one yard. Refusing a 0.8 yd courtyard lip left the tank
// unable to step at all (live, Dire Maul West, 13 Dec).
const bodyGroundDrop = 1

type BodyMotionSample struct {
	At       time.Duration
	Point    Point
	Settling bool
	// FallTime is measured from leaving support. Swimming marks contact with verified deep water.
	FallTime time.Duration
	Swimming bool
}

// PlanBodyMotionContext measures one caller-selected local input independently
// of FindPath and the full route's ledge/step checks. It requires real physical
// support and body clearance at every sample, including a supported landing.
func PlanBodyMotionContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, speed float64, duration time.Duration, jump bool) ([]BodyMotionSample, error) {
	return planBodyMotionContext(ctx, dataDir, mapID, start, bearing, speed, duration, jump, false, nil)
}

// PlanBodyLandingContext checks a deliberate forward input all the way to its
// first physical landing, including a verified ordinary swimmable surface.
func PlanBodyLandingContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, speed float64, duration time.Duration, jump bool) ([]BodyMotionSample, error) {
	return planBodyMotionContext(ctx, dataDir, mapID, start, bearing, speed, duration, jump, true, nil)
}

// KnockbackFlight is one ballistic phase. Planning and the physical packet
// clock evaluate the same displacement, including the age of a continuing fall.
type KnockbackFlight struct {
	Start                    Point
	Bearing, Speed, Vertical float64
	FallAge                  time.Duration
}

func (f KnockbackFlight) position(elapsed float64) Point {
	prior := f.FallAge.Seconds()
	sin, cos := math.Sincos(f.Bearing)
	return Point{
		X: f.Start.X + float32(cos*f.Speed*elapsed),
		Y: f.Start.Y + float32(sin*f.Speed*elapsed),
		Z: f.Start.Z + float32(bodyElevation(prior+elapsed, f.Vertical)-bodyElevation(prior, f.Vertical)),
	}
}

func (f KnockbackFlight) Point(elapsed time.Duration) Point {
	return f.position(elapsed.Seconds())
}

// Slide retains only the velocity parallel to the measured wall. Side contact
// keeps the original gravity clock. A qualified top contact starts a new fall.
func (f KnockbackFlight) Slide(impact movementinfo.KnockbackImpact) KnockbackFlight {
	at := time.Duration(impact.AtMs) * time.Millisecond
	sin, cos := math.Sincos(f.Bearing)
	x, y := impact.Tangent(f.Speed*cos, f.Speed*sin)
	next := KnockbackFlight{Start: f.Point(at), Bearing: math.Atan2(y, x), Speed: math.Hypot(x, y),
		Vertical: f.Vertical, FallAge: f.FallAge + at}
	if impact.RestartFall {
		next.Vertical, next.FallAge = 0, 0
	}
	return next
}

// KnockbackPoint is the free-flight position at the given age. Only a fully
// collision-measured trajectory authorizes reporting this position.
func KnockbackPoint(start Point, bearing, horizontal, initial float64, elapsed time.Duration) Point {
	return (KnockbackFlight{Start: start, Bearing: bearing, Speed: horizontal, Vertical: initial}).Point(elapsed)
}

type bodyFallSource struct {
	elapsed        time.Duration
	initial        float64
	impulse        bool
	horizontalStop *knockbackHorizontalStop
}

// PlanBodyGravityContext measures gravity from an unsupported observed pose
// after forward input has stopped. At is time from here; FallTime includes the
// supplied age of a known fall. A fresh stationary body can begin with age zero.
func PlanBodyGravityContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing float64, elapsedFall time.Duration, initialJumpVelocity float64) ([]BodyMotionSample, error) {
	if elapsedFall < 0 || initialJumpVelocity != 0 && math.Abs(initialJumpVelocity-BodyJumpVelocity) > .0001 ||
		math.IsNaN(initialJumpVelocity) || !BodyFlightInRange(elapsedFall, 0, initialJumpVelocity) {
		return nil, errors.New("invalid observed fall source")
	}
	return planBodyMotionContext(ctx, dataDir, mapID, start, bearing, 0, 0, false, true, &bodyFallSource{elapsed: elapsedFall, initial: initialJumpVelocity})
}

// PlanKnockbackContext measures an actual server impulse to its first
// physical contact. Initial velocity is positive upward in world coordinates.
type KnockbackContact struct {
	Path              []BodyMotionSample
	HorizontalStopped bool
	HorizontalStopAt  time.Duration
	Impact            *movementinfo.KnockbackImpact
}

type knockbackHorizontalStop struct {
	leaving      []knockbackSupportFace
	clearExcept  func(Point, Point, []knockbackSupportFace) (bool, error)
	sweep        func(Point, Point) (knockbackBodyContact, bool, error)
	impact       *movementinfo.KnockbackImpact
	continuation bool
	stopped      bool
	at           time.Duration
}

func PlanKnockbackContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, horizontal, initial float64) ([]BodyMotionSample, error) {
	contact, err := PlanKnockbackContactContext(ctx, dataDir, mapID, start, bearing, horizontal, initial)
	return contact.Path, err
}

// KnockbackContactRefusal classifies planner errors for the module log.
// Geometry errors can contain coordinates and local asset paths.
func KnockbackContactRefusal(err error) string {
	switch {
	case errors.Is(err, errBodyCollision):
		return "static_body_obstruction"
	case errors.Is(err, context.Canceled):
		return "measurement_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "measurement_deadline"
	default:
		return "contact_not_measured"
	}
}

// Follow the actual impulse to a measured floor or water entry. One unique
// vertical wall may remove normal momentum. The remaining corridor, including
// any fall from an ascending body-cap contact, must also be clear.
func PlanKnockbackContactContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, horizontal, initial float64) (KnockbackContact, error) {
	if math.IsNaN(horizontal) || math.IsInf(horizontal, 0) || horizontal < 0 || horizontal > MaxRouteLength ||
		math.IsNaN(initial) || math.IsInf(initial, 0) || math.Abs(initial) > math.Sqrt(4*BodyGravity*worldVerticalLimit) {
		return KnockbackContact{}, errors.New("impulse exceeds measured map envelope")
	}
	stop := &knockbackHorizontalStop{}
	path, err := planBodyMotionContext(ctx, dataDir, mapID, start, bearing, horizontal, 0, false, true, &bodyFallSource{initial: initial, impulse: true, horizontalStop: stop})
	if err != nil {
		return KnockbackContact{}, err
	}
	return KnockbackContact{Path: path, HorizontalStopped: stop.stopped, HorizontalStopAt: stop.at, Impact: stop.impact}, nil
}

func planBodyMotionContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, speed float64, duration time.Duration, jump, allowDrop bool, gravity *bodyFallSource) ([]BodyMotionSample, error) {
	return planBodyWithSurfaceContext(ctx, dataDir, mapID, start, bearing, speed, duration, jump, allowDrop, gravity, nil)
}

// MovingSurface supplies actual model collision at a bound world pose. Routes
// use the separate eroded Recast corridor; the actuator checks each body input
// against this model, the underlying world and its actual water surfaces.
type MovingSurface struct {
	Transform SurfaceTransform
	Model     *TransportSurface
}

func PlanSurfaceBodyContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, speed float64, duration time.Duration, jump, allowWater bool, surface MovingSurface) ([]BodyMotionSample, error) {
	if surface.Model == nil || !surface.Transform.Valid() {
		return nil, errors.New("received moving model and finite transform required")
	}
	return planBodyWithSurfaceContext(ctx, dataDir, mapID, start, bearing, speed, duration, jump, allowWater, nil, &surface)
}

func PlanSurfaceGravityContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing float64, elapsed time.Duration, initial float64, surface MovingSurface) ([]BodyMotionSample, error) {
	if surface.Model == nil || !surface.Transform.Valid() || elapsed < 0 || math.IsNaN(initial) || math.IsInf(initial, 0) ||
		initial != 0 && math.Abs(initial-BodyJumpVelocity) > .0001 {
		return nil, errors.New("current moving surface and actual fall source required")
	}
	return planBodyWithSurfaceContext(ctx, dataDir, mapID, start, bearing, 0, 0, false, true, &bodyFallSource{elapsed: elapsed, initial: initial}, &surface)
}

// bodyInputMax is the longest ordinary (non-jump) press the planner samples.
// It matches the binding's maxBodyInputMs so a press Lua may ask for can run.
const bodyInputMax = 2500 * time.Millisecond

// BodyInputSampleLimit bounds the trajectory one ordinary press or hop can
// return: its start, one sample per 50 ms of the longer of bodyInputMax and
// BodyMotionHorizon, and the clipped final sample.
const BodyInputSampleLimit = 2 + int(max(bodyInputMax, BodyMotionHorizon)/(50*time.Millisecond))

func planBodyWithSurfaceContext(ctx context.Context, dataDir string, mapID uint32, start Point, bearing, speed float64, duration time.Duration, jump, allowDrop bool, gravity *bodyFallSource, surface *MovingSurface) ([]BodyMotionSample, error) {
	if !worldPoint(start) || math.IsNaN(bearing) || math.IsInf(bearing, 0) || gravity == nil && (speed < .1 || speed > 14 || math.IsNaN(speed) ||
		!jump && (duration < time.Millisecond || duration > bodyInputMax)) {
		return nil, errors.New("finite current pose, observed speed and bounded body input required")
	}
	if !allowDrop {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	end := start
	end.X += float32(math.Cos(bearing) * speed)
	end.Y += float32(math.Sin(bearing) * speed)
	window, err := newMapWindow(mapID, start, end)
	if err != nil {
		return nil, err
	}
	dir, err := mapDataDirectory(dataDir)
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-currentMapPlanners.gate:
	}
	defer func() { currentMapPlanners.gate <- struct{}{} }()
	p, err := cachedMapPlannerMode(ctx, dir, window, surface != nil)
	if err != nil {
		return nil, err
	}
	floor := func(q Point, above, below float32) (float32, bool, error) {
		// heightContext measures depth from its elevated ray origin, whereas
		// this adapter's below parameter measures from q.Z itself.
		h, known, err := p.floors.heightContext(ctx, q, q.Z, above, above+below)
		if err != nil {
			return 0, false, err
		}
		terrain, ok, err := p.terrain(q)
		if err != nil {
			return 0, false, err
		}
		if ok && finite(terrain) && terrain >= q.Z-below && terrain <= q.Z+above && (!known || terrain > h) {
			h, known = terrain, true
		}
		if surface != nil {
			local := surface.Transform.Local(q)
			height, hit, err := surface.Model.Height(ctx, local, above/surface.Transform.Scale, below/surface.Transform.Scale)
			if err != nil {
				return 0, false, err
			}
			worldHeight := surface.Transform.Origin.Z + surface.Transform.Scale*height
			if hit && (!known || worldHeight > h) {
				h, known = worldHeight, true
			}
		}
		return h, known, nil
	}
	clearExcept := func(a, b Point, leaving []knockbackSupportFace) (bool, error) {
		if allowDrop {
			// MAP terrain is single-valued and is separate from VMAP rays.
			// Crossing it from above blocks the chord even under an unrelated
			// WMO roof. A body already underneath may traverse a real cavern.
			from, startKnown, err := p.terrain(a)
			if err != nil {
				return false, err
			}
			to, endKnown, err := p.terrain(b)
			if err != nil {
				return false, err
			}
			if startKnown && endKnown && a.Z >= from && b.Z < to {
				return false, nil
			}
		}
		var clear bool
		var err error
		if gravity != nil && gravity.impulse {
			// Collision localization must not turn a sub-centimetre wall chord
			// into the ordinary spell-LOS short-distance shortcut.
			clear, err = p.floors.lineOfSightExcept(ctx, a, b, 0, leaving)
		} else {
			clear, err = p.floors.lineOfSight(ctx, a, b)
		}
		if err != nil || !clear || surface == nil {
			return clear, err
		}
		return surface.Model.Clear(ctx, surface.Transform.Local(a), surface.Transform.Local(b))
	}
	clear := func(a, b Point) (bool, error) { return clearExcept(a, b, nil) }
	if allowDrop {
		water := func(q Point, top, bottom float32) (float32, bool, error) {
			return p.deepWaterBetween(ctx, q, top, bottom)
		}
		if gravity != nil {
			feet := bodyFootprintFloor(floor)
			if gravity.impulse {
				gravity.horizontalStop.clearExcept = clearExcept
				gravity.horizontalStop.sweep = func(a, b Point) (knockbackBodyContact, bool, error) { return p.floors.knockbackBodyContact(ctx, a, b) }
				path, err := traceBodyFallWithHorizontalStop(ctx, []BodyMotionSample{{Point: start}}, bearing, speed, gravity.initial, 0, true, floor, clear, water, gravity.horizontalStop)
				if err != nil {
					return nil, err
				}
				last := path[len(path)-1]
				if !last.Swimming {
					if err := verifyDryImpulseContact(last.Point, water, clear); err != nil {
						return nil, err
					}
				}
				return path, nil
			}
			launch := surface != nil && gravity.elapsed == 0 && math.Abs(gravity.initial-BodyJumpVelocity) < .0001
			if h, supported, err := feet(start, .025, .025); err != nil || supported && finite(h) && !launch {
				if err != nil {
					return nil, err
				}
				return nil, errors.New("observed body is already on measured support")
			}
			if _, wet, err := water(start, start.Z+swimImmersion+.025, start.Z+swimImmersion-.025); err != nil || wet {
				if err != nil {
					return nil, err
				}
				return nil, errors.New("observed body is already at measured water contact")
			}
			points := []BodyMotionSample{{Point: start, Settling: true, FallTime: gravity.elapsed}}
			return traceBodyFall(ctx, points, bearing, 0, gravity.initial, gravity.elapsed, true, floor, clear, water)
		}
		return planBodyInput(ctx, start, bearing, speed, duration, jump, floor, clear, water)
	}
	return planBodyMotion(ctx, start, bearing, speed, duration, jump, floor, clear)
}

func planBodyMotion(ctx context.Context, start Point, bearing, speed float64, duration time.Duration, jump bool,
	floor func(Point, float32, float32) (float32, bool, error), clear func(Point, Point) (bool, error)) ([]BodyMotionSample, error) {
	return planBodyInput(ctx, start, bearing, speed, duration, jump, floor, clear, nil)
}

type bodyFloor func(Point, float32, float32) (float32, bool, error)
type bodyClear func(Point, Point) (bool, error)
type bodyWater func(Point, float32, float32) (float32, bool, error)

// A circular foot corridor has the same support after changing facing.
// Its first supported point can touch a slope before the center ray does.
func bodyFootprintFloor(floor bodyFloor) bodyFloor {
	return func(q Point, above, below float32) (float32, bool, error) {
		return highestBodyFloor(q, true, func(probe Point) (float32, bool, error) {
			return floor(probe, above, below)
		})
	}
}

func highestBodyFloor(q Point, footprint bool, sample func(Point) (float32, bool, error)) (float32, bool, error) {
	h, found, err := sample(q)
	if err != nil {
		return 0, false, err
	}
	if !footprint {
		return h, found, nil
	}
	for i := 0; i < 8; i++ {
		angle := float64(i) * math.Pi / 4
		probe := q
		probe.X += float32(.25 * math.Cos(angle))
		probe.Y += float32(.25 * math.Sin(angle))
		other, ok, err := sample(probe)
		if err != nil {
			return 0, false, err
		}
		if ok && (!found || other > h) {
			h, found = other, true
		}
	}
	return h, found, nil
}

func planBodyInput(ctx context.Context, start Point, bearing, speed float64, duration time.Duration, jump bool,
	floor bodyFloor, clear bodyClear, water bodyWater) ([]BodyMotionSample, error) {
	seconds := BodyMotionHorizon.Seconds()
	maxDrop := BodyGravity * seconds * seconds / 2
	h, known, err := floor(start, .5, float32(maxDrop))
	if err == nil && water != nil && (!known || math.Abs(float64(h-start.Z)) > .025) {
		if foot, ok, e := bodyFootprintFloor(floor)(start, .025, .025); e != nil {
			err = e
		} else if ok {
			h, known = foot, true
		}
	}
	if err != nil {
		return nil, fmt.Errorf("body start support query: start_z=%g measured_z=%g known=%t: %w", start.Z, h, known, err)
	}
	if !known || !finite(h) {
		return nil, fmt.Errorf("body start support unknown: start_z=%g measured_z=%g known=%t fall_horizon=%s", start.Z, h, known, BodyMotionHorizon)
	}
	drop := float64(start.Z) - float64(h)
	// The same measured contact band applies on either side of the observed
	// pose; float32 floor sampling may place support slightly above its Z.
	if drop < -.025 || drop > maxDrop {
		return nil, fmt.Errorf("body start outside measured support: start_z=%g measured_z=%g drop=%g maximum_gravity_drop=%g", start.Z, h, drop, maxDrop)
	}
	if drop > .025 {
		// Complete only the fall. A later Lua decision may request the step
		// or hop from the landed pose; never jump from unsupported midair.
		return planBodySettling(ctx, start, h, bearing, clear)
	}
	points := []BodyMotionSample{{Point: start}}
	if water != nil && jump {
		return traceBodyLanding(ctx, points, bearing, speed, BodyJumpVelocity, floor, clear, water)
	}
	limit := duration
	if jump {
		limit = BodyMotionHorizon
	}
	minimumLanding := start.Z + float32(BodyJumpVelocity*seconds-BodyGravity*seconds*seconds/2)
	maximumLanding := start.Z + float32(BodyJumpVelocity*BodyJumpVelocity/(2*BodyGravity))
	for at := 50 * time.Millisecond; at <= limit+50*time.Millisecond; at += 50 * time.Millisecond {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if at > limit {
			if jump {
				break
			}
			at = limit
		}
		seconds := at.Seconds()
		previous := points[len(points)-1].Point
		q := Point{start.X + float32(math.Cos(bearing)*speed*seconds), start.Y + float32(math.Sin(bearing)*speed*seconds), previous.Z}
		if jump {
			q.Z = start.Z + float32(BodyJumpVelocity*seconds-BodyGravity*seconds*seconds/2)
		}
		above, below := float32(bodyGroundStep), float32(1)
		if jump {
			// Search to the lowest landing reachable during this finite
			// flight. A fixed depth from the apex can hide valid support.
			below = float32(math.Max(0, float64(q.Z-minimumLanding)))
		}
		h, known, err = floor(q, above, below)
		if water != nil && !jump && err == nil && (!known || finite(h) && h < previous.Z-bodyGroundStep) {
			return traceBodyLanding(ctx, points, bearing, speed, 0, floor, clear, water)
		}
		if err != nil || !known || !finite(h) {
			return nil, fmt.Errorf("body probe lacks a measured physical floor: at=%s sample=(%g,%g,%g) search=[%g,%g] measured_z=%g known=%t error=%v", at, q.X, q.Y, q.Z, q.Z-below, q.Z+above, h, known, err)
		}
		landed := jump && BodyJumpVelocity-BodyGravity*seconds < 0 && q.Z <= h+.025
		if !jump {
			if float64(h-previous.Z) > bodyGroundStep || float64(previous.Z-h) > bodyGroundDrop {
				return nil, errors.New("body ground probe intersects an unsupported step")
			}
			q.Z = h
		} else if landed {
			if h < minimumLanding || h > maximumLanding || previous.Z < h-.05 {
				return nil, errors.New("body hop has no reachable nearby landing")
			}
			q.Z = h
		} else if q.Z < h-.025 {
			return nil, errors.New("body hop intersects physical floor before clearing it")
		}
		if err := clearBodyMotionSegment(previous, q, bearing, clear); err != nil {
			if water != nil && !jump && h < previous.Z-.025 {
				// A descending lip can support the center foot sample while the
				// body straddles its rim. Try the unobstructed gravity trajectory.
				return traceBodyLanding(ctx, points, bearing, speed, 0, floor, clear, water)
			}
			return nil, err
		}
		points = append(points, BodyMotionSample{At: at, Point: q})
		if landed || !jump && at >= duration {
			return points, nil
		}
	}
	return nil, errors.New("body hop did not find a supported landing within normal flight time")
}

// A fall starts at the exact observed unsupported pose, with zero initial
// vertical velocity. Every XY stays fixed and the terminal Z is the measured
// physical floor, reached after its actual normal-gravity flight time.
func planBodySettling(ctx context.Context, start Point, floor float32, bearing float64, clear func(Point, Point) (bool, error)) ([]BodyMotionSample, error) {
	flight := time.Duration(math.Sqrt(2*(float64(start.Z)-float64(floor))/BodyGravity) * float64(time.Second))
	if flight <= 0 || flight > BodyMotionHorizon {
		return nil, fmt.Errorf("body settling flight outside envelope: start_z=%g measured_z=%g duration=%s", start.Z, floor, flight)
	}
	points := []BodyMotionSample{{Point: start, Settling: true}}
	for at := 50 * time.Millisecond; ; at += 50 * time.Millisecond {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		landed := at >= flight
		if landed {
			at = flight
		}
		q := start
		seconds := at.Seconds()
		q.Z = start.Z - float32(BodyGravity*seconds*seconds/2)
		if landed {
			q.Z = floor
		}
		if err := clearBodyMotionSegment(points[len(points)-1].Point, q, bearing, clear); err != nil {
			return nil, err
		}
		points = append(points, BodyMotionSample{At: at, Point: q, Settling: true})
		if landed {
			return points, nil
		}
	}
}

var errBodyCollision = errors.New("body probe corridor intersects static collision")

func clearBodyMotionSegment(from, to Point, bearing float64, clear func(Point, Point) (bool, error)) error {
	return clearBodyAtHeights(from, to, bearing, true, clear)
}

func clearBodyAtHeights(from, to Point, bearing float64, includeFeet bool, clear bodyClear) error {
	// Parallel foot/torso/head rays bound the same short body corridor for
	// ordinary movement and gravity-only settling.
	for _, height := range []float32{.1, .9, 1.7} {
		if height == .1 && !includeFeet {
			continue
		}
		for _, side := range []float64{-.25, 0, .25} {
			a, b := from, to
			dx, dy := float32(-math.Sin(bearing)*side), float32(math.Cos(bearing)*side)
			a.X, a.Y, a.Z = a.X+dx, a.Y+dy, a.Z+height
			b.X, b.Y, b.Z = b.X+dx, b.Y+dy, b.Z+height
			visible, err := clear(a, b)
			if err != nil {
				return err
			}
			if !visible {
				return errBodyCollision
			}
		}
	}
	return nil
}
