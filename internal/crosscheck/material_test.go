package crosscheck_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"languagerelay/internal/archive"
	"languagerelay/internal/crosscheck"
	"languagerelay/internal/ingest"
	"languagerelay/internal/replay"
)

func loadRecorder(t *testing.T, name string) archive.Snapshot {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	show, err := ingest.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("fixture %s must decode: %v", name, err)
	}
	sum := sha256.Sum256(raw)
	return archive.Snapshot{Show: show, SHA256: hex.EncodeToString(sum[:])}
}

func pairRequest(elapsed int64) crosscheck.Request {
	return crosscheck.Request{
		Title:     "开场段德语双档对照",
		A:         crosscheck.Ref{ShowID: "harbor-rec-a", SegmentID: "a-open"},
		B:         crosscheck.Ref{ShowID: "harbor-rec-b", SegmentID: "b-seg-01"},
		ElapsedMS: elapsed,
	}
}

func targetRow(t *testing.T, material crosscheck.Material, target string) crosscheck.TargetRow {
	t.Helper()
	for _, row := range material.Rows {
		if row.Target == target {
			return row
		}
	}
	t.Fatalf("target %s missing from rows %+v", target, material.Rows)
	return crosscheck.TargetRow{}
}

// TestBuildAlignsByElapsedFromSpeechStart is the core scenario of the task:
// at the same 800 ms elapsed frame, recorder A's clock cuts at 1800 ms and
// shows the valid German chain completing exactly on the boundary, while
// recorder B's clock cuts at 6000 ms and has no German output yet — only the
// arrived English pivot and the in-progress German listen.
func TestBuildAlignsByElapsedFromSpeechStart(t *testing.T) {
	a := loadRecorder(t, "recorder-a.json")
	b := loadRecorder(t, "recorder-b.json")
	material, err := crosscheck.Build(pairRequest(800), a, b)
	if err != nil {
		t.Fatal(err)
	}

	if want := (crosscheck.Timing{SegmentStartMS: 1000, ElapsedMS: 800, CutoffMS: 1800, Frame: "elapsed_from_speech_start"}); material.A.Timing != want {
		t.Fatalf("side A timing = %+v, want %+v", material.A.Timing, want)
	}
	if want := (crosscheck.Timing{SegmentStartMS: 5200, ElapsedMS: 800, CutoffMS: 6000, Frame: "elapsed_from_speech_start"}); material.B.Timing != want {
		t.Fatalf("side B timing = %+v, want %+v", material.B.Timing, want)
	}
	if material.A.SnapshotSHA256 != a.SHA256 || material.B.SnapshotSHA256 != b.SHA256 {
		t.Fatal("material must bind both snapshot fingerprints")
	}

	deA := targetRow(t, material, "de")
	if len(deA.A) != 1 || len(deA.B) != 1 {
		t.Fatalf("de rows: %+v", deA)
	}
	aDE := deA.A[0]
	if aDE.Status != replay.Covered || aDE.SelectedID != "a-de-main" ||
		aDE.ElapsedMS == nil || *aDE.ElapsedMS != 800 {
		t.Fatalf("A de at T=800 should be covered by a-de-main at elapsed 800: %+v", aDE)
	}
	if len(aDE.Candidates) != 2 || aDE.Candidates[0].ID != "a-de-early" ||
		aDE.Candidates[0].Fault == nil || aDE.Candidates[0].Fault.Code != "heard_before_ready" ||
		aDE.Candidates[1].Fault != nil {
		t.Fatalf("A de candidates must keep the early invalid attempt first: %+v", aDE.Candidates)
	}
	bDE := deA.B[0]
	if bDE.Status != replay.Missing || bDE.SelectedID != "" || len(bDE.Candidates) != 0 {
		t.Fatalf("B de at T=800 must be faithfully missing target output: %+v", bDE)
	}

	fr := targetRow(t, material, "fr")
	if len(fr.A) != 1 || fr.A[0].Status != replay.Covered || len(fr.B) != 1 || fr.B[0].Status != replay.Covered {
		t.Fatalf("fr alignment should be covered on both sides: %+v", fr)
	}

	if got := arrivedIDs(material.A.Arrived); !equalStrings(got, []string{"a-pivot-en", "a-de-early", "a-fr-direct", "a-de-main"}) {
		t.Fatalf("A arrived roster order/ids: %v", got)
	}
	wantElapsed := []int64{400, 600, 700, 800}
	for i, hop := range material.A.Arrived {
		if hop.VoicedElapsedMS != wantElapsed[i] || !hop.ParentArrived {
			t.Fatalf("A arrived hop %d wrong offsets/parent: %+v", i, hop)
		}
	}
	if len(material.A.Pending) != 0 {
		t.Fatalf("A should have no pending hops at T=800: %+v", material.A.Pending)
	}
	if got := arrivedIDs(material.B.Arrived); !equalStrings(got, []string{"b-en-pivot", "b-fr-direct"}) {
		t.Fatalf("B arrived roster: %v", got)
	}
	if material.B.Arrived[0].VoicedElapsedMS != 400 || material.B.Arrived[1].VoicedElapsedMS != 700 {
		t.Fatalf("B arrived elapsed offsets: %+v", material.B.Arrived)
	}
	if len(material.B.Pending) != 1 || material.B.Pending[0].ID != "b-de-live" ||
		material.B.Pending[0].HeardElapsedMS != 550 || material.B.Pending[0].VoicedElapsedMS != 950 {
		t.Fatalf("B pending relay must record the in-progress German hop: %+v", material.B.Pending)
	}
}

// TestCutoffBoundariesInclusive verifies the same inclusive cutoff rule the
// replay API uses, on both clocks: completion exactly at T enters; one ms
// earlier does not.
func TestCutoffBoundariesInclusive(t *testing.T) {
	a := loadRecorder(t, "recorder-a.json")
	b := loadRecorder(t, "recorder-b.json")

	priorA, err := crosscheck.Build(pairRequest(799), a, b)
	if err != nil {
		t.Fatal(err)
	}
	if row := targetRow(t, priorA, "de"); row.A[0].Status != replay.Broken || row.A[0].SelectedID != "" {
		t.Fatalf("A at T=799 (cutoff 1799) must show only the faulty early candidate: %+v", row.A[0])
	}

	priorB, err := crosscheck.Build(pairRequest(949), a, b)
	if err != nil {
		t.Fatal(err)
	}
	row := targetRow(t, priorB, "de")
	if row.B[0].Status != replay.Missing {
		t.Fatalf("B at T=949 (cutoff 6149) must still lack German output: %+v", row.B[0])
	}
	if len(priorB.B.Pending) != 1 || priorB.B.Pending[0].ID != "b-de-live" {
		t.Fatalf("B at T=949 should still show b-de-live in progress: %+v", priorB.B.Pending)
	}

	readyB, err := crosscheck.Build(pairRequest(950), a, b)
	if err != nil {
		t.Fatal(err)
	}
	row = targetRow(t, readyB, "de")
	if row.B[0].Status != replay.Covered || row.B[0].SelectedID != "b-de-live" ||
		row.B[0].ElapsedMS == nil || *row.B[0].ElapsedMS != 950 {
		t.Fatalf("B at T=950 (cutoff 6150, exact completion) must be covered: %+v", row.B[0])
	}
	if len(readyB.B.Pending) != 0 || len(readyB.B.Arrived) != 3 {
		t.Fatalf("B roster at exact completion: arrived=%+v pending=%+v", readyB.B.Arrived, readyB.B.Pending)
	}
}

func TestMaterialIsRecomputableAndStable(t *testing.T) {
	a := loadRecorder(t, "recorder-a.json")
	b := loadRecorder(t, "recorder-b.json")
	req := pairRequest(800)
	first, err := crosscheck.Build(req, a, b)
	if err != nil {
		t.Fatal(err)
	}
	second, err := crosscheck.Build(req, a, b)
	if err != nil {
		t.Fatal(err)
	}
	if diff := crosscheck.Diff(first, second); len(diff) != 0 {
		t.Fatalf("identical rebuilds must agree: %v", diff)
	}

	// A saved sheet survives a JSON read-back and still recomputes.
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var saved crosscheck.Material
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	fresh, err := crosscheck.Build(saved.Request, a, b)
	if err != nil {
		t.Fatal(err)
	}
	if diff := crosscheck.Diff(saved, fresh); len(diff) != 0 {
		t.Fatalf("read-back material must recompute identically, drift=%v", diff)
	}

	// A later change to one archive fingerprint is detected, never silently
	// folded into the frozen comparison.
	tampered := a
	tampered.SHA256 = strings.Repeat("0", 64)
	drift := crosscheck.Diff(saved, mustBuild(t, req, tampered, b))
	if len(drift) == 0 {
		t.Fatal("expected drift when a snapshot fingerprint changes")
	}
}

func TestRequestValidationAndMissingSegment(t *testing.T) {
	a := loadRecorder(t, "recorder-a.json")
	b := loadRecorder(t, "recorder-b.json")

	badElapsed := pairRequest(86400000) // A start 1000 + T exceeds the 24h clock
	if _, err := crosscheck.Build(badElapsed, a, b); !errors.Is(err, crosscheck.ErrInvalidRequest) {
		t.Fatalf("overflow cutoff should be invalid, got %v", err)
	}
	badKey := pairRequest(800)
	badKey.A.ShowID = "../escape"
	if _, err := crosscheck.Build(badKey, a, b); !errors.Is(err, crosscheck.ErrInvalidRequest) {
		t.Fatalf("bad show key should be invalid, got %v", err)
	}
	missing := pairRequest(800)
	missing.A.SegmentID = "does-not-exist"
	if _, err := crosscheck.Build(missing, a, b); !errors.Is(err, crosscheck.ErrSegmentMissing) {
		t.Fatalf("missing segment should be ErrSegmentMissing, got %v", err)
	}
}

func TestStoreFreezesSheetsAndSurvivesReopen(t *testing.T) {
	a := loadRecorder(t, "recorder-a.json")
	b := loadRecorder(t, "recorder-b.json")
	dir := filepath.Join(t.TempDir(), "cross-checks")
	store, err := crosscheck.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	material, err := store.Create(pairRequest(800), a, b, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(material.ID, "cc-") || len(material.ID) != len("cc-")+24 || material.CreatedAt == "" {
		t.Fatalf("bad frozen identity: %+v", material)
	}

	loaded, err := store.Load(material.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Request != material.Request || loaded.A.Timing != material.A.Timing ||
		len(loaded.Rows) != len(material.Rows) {
		t.Fatalf("loaded sheet disagrees: %+v", loaded)
	}
	items, err := store.List()
	if err != nil || len(items) != 1 {
		t.Fatalf("list = %+v err=%v", items, err)
	}
	if items[0].ID != material.ID || items[0].ElapsedMS != 800 ||
		!equalStrings(items[0].Targets, []string{"de", "fr"}) {
		t.Fatalf("unexpected summary: %+v", items[0])
	}

	// Reopen through a fresh store handle, as a process restart would.
	reopened, err := crosscheck.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Load(material.ID); err != nil {
		t.Fatalf("sheet must survive reopen: %v", err)
	}
	if _, err := reopened.Load("cc-000000000000000000000000"); !errors.Is(err, crosscheck.ErrNotFound) {
		t.Fatalf("unknown id should be ErrNotFound, got %v", err)
	}
	if _, err := reopened.Load("../etc/passwd"); !errors.Is(err, crosscheck.ErrNotFound) {
		t.Fatalf("path-like id must be rejected as not found, got %v", err)
	}
}

func mustBuild(t *testing.T, req crosscheck.Request, a, b archive.Snapshot) crosscheck.Material {
	t.Helper()
	m, err := crosscheck.Build(req, a, b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func arrivedIDs(hops []crosscheck.ArrivedHop) []string {
	ids := make([]string, 0, len(hops))
	for _, hop := range hops {
		ids = append(ids, hop.ID)
	}
	return ids
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
