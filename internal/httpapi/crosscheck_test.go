package httpapi_test

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"languagerelay/internal/crosscheck"
	"languagerelay/internal/replay"
)

func recorderFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func dualPairBody(elapsed int64, mutate func(map[string]any)) []byte {
	body := map[string]any{
		"title":      "开场段德语双档对照",
		"elapsed_ms": elapsed,
		"a":          map[string]string{"show_id": "harbor-rec-a", "segment_id": "a-open"},
		"b":          map[string]string{"show_id": "harbor-rec-b", "segment_id": "b-seg-01"},
	}
	if mutate != nil {
		mutate(body)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err) // the body only contains strings and ints
	}
	return raw
}

func TestCrossCheckDualRecordersThroughWorkbench(t *testing.T) {
	dir := t.TempDir()
	api := openDesk(t, dir)
	checkCode(t, input(api, "POST", "/shows", recorderFixture(t, "recorder-a.json")), 201)
	checkCode(t, input(api, "POST", "/shows", recorderFixture(t, "recorder-b.json")), 201)

	created := input(api, "POST", "/cross-checks", dualPairBody(800, nil))
	checkCode(t, created, 201)
	if location := created.Header().Get("Location"); !strings.HasPrefix(location, "/cross-checks/cc-") {
		t.Fatalf("unexpected location %q", location)
	}
	material := decode[crosscheck.Material](t, created)
	if material.ID == "" || material.CreatedAt == "" {
		t.Fatalf("material not frozen: %+v", material)
	}
	if material.A.Timing.CutoffMS != 1800 || material.B.Timing.CutoffMS != 6000 {
		t.Fatalf("alignment cutoffs wrong: A=%+v B=%+v", material.A.Timing, material.B.Timing)
	}
	var deA, deB *replay.Result
	for _, row := range material.Rows {
		if row.Target == "de" {
			deA = &row.A[0]
			deB = &row.B[0]
		}
	}
	if deA == nil || deB == nil || deA.Status != "covered" || deA.SelectedID != "a-de-main" ||
		deB.Status != "missing" {
		t.Fatalf("aligned de rows wrong: A=%+v B=%+v", deA, deB)
	}
	if len(material.A.Arrived) != 4 || len(material.B.Arrived) != 2 || len(material.B.Pending) != 1 {
		t.Fatalf("rosters wrong: A arr=%d B arr=%d B pending=%d",
			len(material.A.Arrived), len(material.B.Arrived), len(material.B.Pending))
	}

	// List and read-back.
	listRes := request(api, "GET", "/cross-checks", nil)
	checkCode(t, listRes, 200)
	var list struct {
		Items []crosscheck.Summary `json:"items"`
	}
	if err := json.NewDecoder(listRes.Body).Decode(&list); err != nil || len(list.Items) != 1 {
		t.Fatalf("list: %+v err=%v", list, err)
	}
	if list.Items[0].ID != material.ID || len(list.Items[0].Targets) != 2 {
		t.Fatalf("bad summary: %+v", list.Items[0])
	}
	got := request(api, "GET", "/cross-checks/"+material.ID, nil)
	checkCode(t, got, 200)
	readBack := decode[crosscheck.Material](t, got)
	if readBack.ID != material.ID || readBack.Request.ElapsedMS != 800 ||
		readBack.B.Pending[0].ID != "b-de-live" {
		t.Fatalf("read-back material changed: %+v", readBack)
	}

	// CSV read-back carries both sides' actual time points and outcomes.
	csvRes := request(api, "GET", "/cross-checks/"+material.ID+"/evidence.csv", nil)
	checkCode(t, csvRes, 200)
	if ct := csvRes.Header().Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Fatalf("unexpected content type %q", ct)
	}
	rows, err := csv.NewReader(csvRes.Body).ReadAll()
	if err != nil || len(rows) != 5 {
		t.Fatalf("csv rows=%d err=%v", len(rows), err)
	}
	columns := map[string]int{}
	for i, name := range rows[0] {
		columns[name] = i
	}
	findRow := func(side, demand string) []string {
		for _, row := range rows[1:] {
			if row[columns["side"]] == side && row[columns["demand_id"]] == demand {
				return row
			}
		}
		return nil
	}
	aDE := findRow("a", "a-open-de")
	if aDE == nil || aDE[columns["cutoff_ms"]] != "1800" || aDE[columns["status"]] != "covered" ||
		aDE[columns["selected_id"]] != "a-de-main" || aDE[columns["snapshot_sha256"]] == "" {
		t.Fatalf("A de csv row wrong: %v", aDE)
	}
	bDE := findRow("b", "b-d-de")
	if bDE == nil || bDE[columns["cutoff_ms"]] != "6000" || bDE[columns["segment_start_ms"]] != "5200" ||
		bDE[columns["status"]] != "missing" || !strings.Contains(bDE[columns["pending_handoffs"]], "b-de-live") {
		t.Fatalf("B de csv row wrong: %v", bDE)
	}

	// Recompute verification against the live archives.
	verify := input(api, "POST", "/cross-checks/"+material.ID+"/verify", nil)
	checkCode(t, verify, 200)
	var verification struct {
		OK       bool                `json:"ok"`
		Drift    []string            `json:"drift"`
		Material crosscheck.Material `json:"material"`
	}
	if err := json.NewDecoder(verify.Body).Decode(&verification); err != nil {
		t.Fatal(err)
	}
	if !verification.OK || len(verification.Drift) != 0 || verification.Material.B.Timing.CutoffMS != 6000 {
		t.Fatalf("verify should reproduce the sheet: %+v", verification)
	}

	// A later aligned moment sees B complete at T=950, but the frozen T=800
	// sheet and its read-back stay unchanged (later results do not override).
	later := input(api, "POST", "/cross-checks", dualPairBody(950, nil))
	checkCode(t, later, 201)
	laterMaterial := decode[crosscheck.Material](t, later)
	var laterBDE *replay.Result
	for _, row := range laterMaterial.Rows {
		if row.Target == "de" {
			laterBDE = &row.B[0]
		}
	}
	if laterBDE.Status != "covered" || laterBDE.SelectedID != "b-de-live" {
		t.Fatalf("later T=950 check should show B delivered: %+v", laterBDE)
	}
	again := request(api, "GET", "/cross-checks/"+material.ID, nil)
	checkCode(t, again, 200)
	frozenAgain := decode[crosscheck.Material](t, again)
	var frozenBDE *replay.Result
	for _, row := range frozenAgain.Rows {
		if row.Target == "de" {
			frozenBDE = &row.B[0]
		}
	}
	if frozenBDE.Status != "missing" || frozenAgain.ID != material.ID {
		t.Fatalf("the earlier sheet must not be overwritten by the later check: %+v", frozenBDE)
	}

	// Restart the process-equivalent: fresh handlers over the same directory.
	apiRestart := openDesk(t, dir)
	checkCode(t, request(apiRestart, "GET", "/cross-checks/"+material.ID, nil), 200)
	checkCode(t, request(apiRestart, "GET", "/cross-checks", nil), 200)
}

func TestCrossCheckHTTPErrorsAndBaseAPI(t *testing.T) {
	// The plain API constructor (used by the core HTTP tests) exposes the same
	// routes and persists under the store directory.
	baseDir := t.TempDir()
	base := openAPI(t, baseDir)
	checkCode(t, request(base, "POST", "/shows", recorderFixture(t, "recorder-a.json")), 201)
	checkCode(t, request(base, "POST", "/shows", recorderFixture(t, "recorder-b.json")), 201)
	checkCode(t, input(base, "POST", "/cross-checks", dualPairBody(800, nil)), 201)

	dir := t.TempDir()
	api := openDesk(t, dir)
	checkCode(t, input(api, "POST", "/shows", recorderFixture(t, "recorder-a.json")), 201)
	checkCode(t, input(api, "POST", "/shows", recorderFixture(t, "recorder-b.json")), 201)

	missingShow := dualPairBody(800, func(body map[string]any) {
		body["a"] = map[string]string{"show_id": "ghost-show", "segment_id": "a-open"}
	})
	checkCode(t, input(api, "POST", "/cross-checks", missingShow), 404)

	missingSegment := dualPairBody(800, func(body map[string]any) {
		body["b"] = map[string]string{"show_id": "harbor-rec-b", "segment_id": "nope"}
	})
	checkCode(t, input(api, "POST", "/cross-checks", missingSegment), 400)

	badElapsed := dualPairBody(86400000, nil)
	checkCode(t, input(api, "POST", "/cross-checks", badElapsed), 400)

	badJSON := []byte(`{"elapsed_ms":800,"a":{"show_id":"harbor-rec-a","segment_id":"a-open"},"b":{"show_id":"harbor-rec-b","segment_id":"b-seg-01"},"unknown":1}`)
	checkCode(t, input(api, "POST", "/cross-checks", badJSON), 400)

	noContentType := request(api, "POST", "/cross-checks", dualPairBody(800, nil))
	checkCode(t, noContentType, 415)

	checkCode(t, request(api, "GET", "/cross-checks/cc-000000000000000000000000", nil), 404)
	checkCode(t, request(api, "GET", "/cross-checks/not-a-material-id", nil), 404)
	checkCode(t, request(api, "GET", "/cross-checks", nil), 200)
}
