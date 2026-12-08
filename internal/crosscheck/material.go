// Package crosscheck aligns two independently recorded archives of the same
// session. Each recorder keeps its own field clock and its own segment
// numbering, so the only common frame is the elapsed time measured from the
// audible start of the segment chosen in that archive.
//
// A Material is a frozen single-segment review sheet: every per-side view is
// cut at segment_start_ms + common_elapsed_ms on that side's own clock, and
// only handoffs whose translated output had actually completed by that cutoff
// enter the adjudication. Handoffs already heard but not yet voiced are kept
// apart as the current relay in progress. The sheet records both sides' actual
// time points and snapshot fingerprints so it can be recomputed separately
// from either archive.
package crosscheck

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"languagerelay/internal/archive"
	"languagerelay/internal/ingest"
	"languagerelay/internal/model"
	"languagerelay/internal/replay"
)

var (
	// ErrInvalidRequest means the alignment request itself is malformed.
	ErrInvalidRequest = errors.New("invalid cross-check request")
	// ErrSegmentMissing means a referenced show or segment cannot be resolved.
	ErrSegmentMissing = errors.New("cross-check segment is not available")
)

const (
	SideA = "a"
	SideB = "b"

	// MaxTitleRunes bounds the optional human label stored with a sheet.
	MaxTitleRunes = 200
)

// Ref selects one segment inside one recorder archive.
type Ref struct {
	ShowID    string `json:"show_id"`
	SegmentID string `json:"segment_id"`
}

// Request is the input for one dual-recorder check. ElapsedMS is the single
// common duration counted from each chosen segment's own speech start.
type Request struct {
	Title     string `json:"title,omitempty"`
	A         Ref    `json:"a"`
	B         Ref    `json:"b"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

// Validate checks the request shape and the clock arithmetic range.
func (r Request) Validate() error {
	title := strings.TrimSpace(r.Title)
	if len([]rune(title)) > MaxTitleRunes {
		return fmt.Errorf("%w: title is too long", ErrInvalidRequest)
	}
	if err := r.A.validate("a"); err != nil {
		return err
	}
	if err := r.B.validate("b"); err != nil {
		return err
	}
	if r.ElapsedMS < 0 || r.ElapsedMS > model.MaxMS {
		return fmt.Errorf("%w: elapsed_ms must be between 0 and %d", ErrInvalidRequest, model.MaxMS)
	}
	return nil
}

func (r Ref) validate(label string) error {
	if !ingest.ValidKey(r.ShowID) {
		return fmt.Errorf("%w: %s show id is invalid", ErrInvalidRequest, label)
	}
	if !ingest.ValidKey(r.SegmentID) {
		return fmt.Errorf("%w: %s segment id is invalid", ErrInvalidRequest, label)
	}
	return nil
}

// Timing records the three time points that let a reader recompute this side
// of the alignment from the archive's actual clock.
type Timing struct {
	// SegmentStartMS is the chosen segment's at_ms on this recorder clock.
	SegmentStartMS int64 `json:"segment_start_ms"`
	// ElapsedMS is the common elapsed frame from speech start.
	ElapsedMS int64 `json:"elapsed_ms"`
	// CutoffMS is SegmentStartMS + ElapsedMS on this recorder clock.
	CutoffMS int64 `json:"cutoff_ms"`
	// Frame is always "elapsed_from_speech_start".
	Frame string `json:"frame"`
}

// ArrivedHop is a handoff whose output had completed by the cutoff. Its
// elapsed offsets are expressed against the chosen segment's speech start.
type ArrivedHop struct {
	model.Handoff
	HeardElapsedMS  int64 `json:"heard_elapsed_ms"`
	VoicedElapsedMS int64 `json:"voiced_elapsed_ms"`
	// ParentArrived reports whether the parent output was also complete at
	// the cutoff (a direct original-listen hop counts as arrived).
	ParentArrived bool `json:"parent_arrived"`
}

// PendingHop is a handoff the recorder had already heard but whose output had
// not been voiced by the cutoff. It is the relay as it currently exists, not
// a delivered handoff.
type PendingHop struct {
	model.Handoff
	HeardElapsedMS  int64 `json:"heard_elapsed_ms"`
	VoicedElapsedMS int64 `json:"voiced_elapsed_ms"`
}

// Side is the frozen cutoff view of one recorder archive for one segment.
type Side struct {
	Label          string        `json:"label"`
	Ref            Ref           `json:"ref"`
	SnapshotSHA256 string        `json:"snapshot_sha256"`
	Timing         Timing        `json:"timing"`
	Origin         model.Segment `json:"origin"`
	// Report is the proven cutoff replay for exactly this segment; its
	// candidates only contain outputs that had arrived at the cutoff.
	Report replay.Report `json:"report"`
	// Arrived is the strict roster of handoffs completed by the cutoff.
	Arrived []ArrivedHop `json:"arrived_handoffs"`
	// Pending is the faithful in-progress relay observed at the cutoff.
	Pending []PendingHop `json:"pending_handoffs"`
}

// TargetRow aligns the two sides by target language rather than by demand or
// segment id, which differ between independent records. Either slice may be
// empty when that archive has no demand for the language on its chosen segment.
type TargetRow struct {
	Target string          `json:"target"`
	A      []replay.Result `json:"a"`
	B      []replay.Result `json:"b"`
}

// Material is the immutable single-segment dual-recorder review sheet.
type Material struct {
	ID        string      `json:"id,omitempty"`
	CreatedAt string      `json:"created_at,omitempty"`
	Request   Request     `json:"request"`
	A         Side        `json:"a"`
	B         Side        `json:"b"`
	Rows      []TargetRow `json:"rows"`
}

// Build resolves both snapshots and produces the aligned material. It is
// deterministic: the same request and snapshots always yield equal content.
func Build(req Request, snapA, snapB archive.Snapshot) (Material, error) {
	req.Title = strings.TrimSpace(req.Title)
	if err := req.Validate(); err != nil {
		return Material{}, err
	}
	sideA, err := buildSide(SideA, req.A, req.ElapsedMS, snapA)
	if err != nil {
		return Material{}, err
	}
	sideB, err := buildSide(SideB, req.B, req.ElapsedMS, snapB)
	if err != nil {
		return Material{}, err
	}
	return Material{
		Request: req,
		A:       sideA,
		B:       sideB,
		Rows:    alignTargets(sideA.Report, sideB.Report),
	}, nil
}

func buildSide(label string, ref Ref, elapsed int64, snap archive.Snapshot) (Side, error) {
	origin, ok := findSegment(snap.Show, ref.SegmentID)
	if !ok {
		return Side{}, fmt.Errorf("%w: %s/%s", ErrSegmentMissing, ref.ShowID, ref.SegmentID)
	}
	cutoff := origin.AtMS + elapsed
	if cutoff > model.MaxMS {
		return Side{}, fmt.Errorf("%w: %s/%s cutoff %d exceeds the show clock",
			ErrInvalidRequest, ref.ShowID, ref.SegmentID, cutoff)
	}
	cutoffPtr := cutoff
	report := replay.Run(snap.Show, replay.Scope{SegmentID: origin.ID, AtMS: &cutoffPtr})

	hops := make(map[string]model.Handoff, len(snap.Show.Handoffs))
	for _, hop := range snap.Show.Handoffs {
		hops[hop.ID] = hop
	}
	arrived := make([]ArrivedHop, 0)
	pending := make([]PendingHop, 0)
	for _, hop := range snap.Show.Handoffs {
		if hop.SegmentID != origin.ID {
			continue
		}
		if hop.VoicedMS <= cutoff {
			parentArrived := true
			if hop.ParentID != "" {
				parent, exists := hops[hop.ParentID]
				parentArrived = exists && parent.VoicedMS <= cutoff
			}
			arrived = append(arrived, ArrivedHop{
				Handoff:         hop,
				HeardElapsedMS:  hop.HeardMS - origin.AtMS,
				VoicedElapsedMS: hop.VoicedMS - origin.AtMS,
				ParentArrived:   parentArrived,
			})
		} else if hop.HeardMS <= cutoff {
			pending = append(pending, PendingHop{
				Handoff:         hop,
				HeardElapsedMS:  hop.HeardMS - origin.AtMS,
				VoicedElapsedMS: hop.VoicedMS - origin.AtMS,
			})
		}
	}
	slices.SortFunc(arrived, func(x, y ArrivedHop) int {
		return cmp.Or(cmp.Compare(x.VoicedMS, y.VoicedMS), cmp.Compare(x.ID, y.ID))
	})
	slices.SortFunc(pending, func(x, y PendingHop) int {
		return cmp.Or(cmp.Compare(x.HeardMS, y.HeardMS), cmp.Compare(x.ID, y.ID))
	})

	return Side{
		Label:          label,
		Ref:            ref,
		SnapshotSHA256: snap.SHA256,
		Timing: Timing{
			SegmentStartMS: origin.AtMS,
			ElapsedMS:      elapsed,
			CutoffMS:       cutoff,
			Frame:          "elapsed_from_speech_start",
		},
		Origin:  origin,
		Report:  report,
		Arrived: arrived,
		Pending: pending,
	}, nil
}

func findSegment(show model.Show, id string) (model.Segment, bool) {
	for _, segment := range show.Segments {
		if segment.ID == id {
			return segment, true
		}
	}
	return model.Segment{}, false
}

func alignTargets(reportA, reportB replay.Report) []TargetRow {
	targets := make(map[string]*TargetRow)
	order := make([]string, 0)
	ensure := func(target string) *TargetRow {
		row, ok := targets[target]
		if !ok {
			row = &TargetRow{Target: target, A: []replay.Result{}, B: []replay.Result{}}
			targets[target] = row
			order = append(order, target)
		}
		return row
	}
	for _, result := range reportA.Results {
		ensure(result.Demand.Target).A = append(targets[result.Demand.Target].A, result)
	}
	for _, result := range reportB.Results {
		ensure(result.Demand.Target).B = append(targets[result.Demand.Target].B, result)
	}
	slices.Sort(order)
	rows := make([]TargetRow, 0, len(order))
	for _, target := range order {
		rows = append(rows, *targets[target])
	}
	return rows
}

// Diff recomputes the content of a saved sheet against a freshly built one and
// returns human-readable drift descriptions. Empty means the saved material
// is still exactly reproducible from the referenced archives' actual points.
func Diff(saved, fresh Material) []string {
	drift := make([]string, 0)
	compareSide := func(label string, old, now Side) {
		if old.SnapshotSHA256 != now.SnapshotSHA256 {
			drift = append(drift, label+": archive snapshot changed ("+old.SnapshotSHA256+" -> "+now.SnapshotSHA256+")")
		}
		if old.Timing != now.Timing {
			drift = append(drift, label+": alignment time points differ")
		}
		if !reflect.DeepEqual(old.Report, now.Report) {
			drift = append(drift, label+": cutoff replay differs from the saved material")
		}
		if !reflect.DeepEqual(old.Arrived, now.Arrived) {
			drift = append(drift, label+": arrived handoff roster differs")
		}
		if !reflect.DeepEqual(old.Pending, now.Pending) {
			drift = append(drift, label+": in-progress relay roster differs")
		}
	}
	compareSide(SideA, saved.A, fresh.A)
	compareSide(SideB, saved.B, fresh.B)
	if !reflect.DeepEqual(saved.Rows, fresh.Rows) {
		drift = append(drift, "target alignment rows differ")
	}
	return drift
}
