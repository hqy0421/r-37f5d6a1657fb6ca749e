package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"languagerelay/internal/archive"
	"languagerelay/internal/crosscheck"
	"languagerelay/internal/evidence"
	"languagerelay/internal/ingest"
)

const crossCheckBody = 16 << 10

// createCrossCheck builds and freezes a dual-recorder aligned sheet.
func (api API) createCrossCheck(w http.ResponseWriter, req *http.Request) {
	viewHeaders(w)
	if !jsonType(w, req) {
		return
	}
	body := http.MaxBytesReader(w, req.Body, crossCheckBody)
	defer body.Close()
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	var input crosscheck.Request
	if err := decoder.Decode(&input); err != nil {
		problem(w, http.StatusBadRequest, "invalid cross-check request: "+err.Error())
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		if err == nil {
			problem(w, http.StatusBadRequest, "expected one JSON document")
			return
		}
		problem(w, http.StatusBadRequest, "invalid cross-check request")
		return
	}
	if err := input.Validate(); err != nil {
		problem(w, http.StatusBadRequest, err.Error())
		return
	}

	snapA, ok := api.loadCrossSide(w, input.A, "a")
	if !ok {
		return
	}
	snapB, ok := api.loadCrossSide(w, input.B, "b")
	if !ok {
		return
	}
	material, err := api.checks.Create(input, snapA, snapB, time.Now())
	switch {
	case errors.Is(err, crosscheck.ErrInvalidRequest), errors.Is(err, crosscheck.ErrSegmentMissing):
		problem(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, crosscheck.ErrCapacity):
		problem(w, http.StatusConflict, err.Error())
	case err != nil:
		archiveError(w, err)
	default:
		w.Header().Set("Location", "/cross-checks/"+material.ID)
		writeJSON(w, http.StatusCreated, material)
	}
}

func (api API) listCrossChecks(w http.ResponseWriter, _ *http.Request) {
	viewHeaders(w)
	items, err := api.checks.List()
	if err != nil {
		archiveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]crosscheck.Summary{"items": items})
}

func (api API) getCrossCheck(w http.ResponseWriter, req *http.Request) {
	viewHeaders(w)
	material, ok := api.loadCrossMaterial(w, req)
	if ok {
		writeJSON(w, http.StatusOK, material)
	}
}

// verifyCrossCheck recomputes the saved sheet from the currently archived
// snapshots and reports any drift. The saved sheet itself is never modified.
func (api API) verifyCrossCheck(w http.ResponseWriter, req *http.Request) {
	viewHeaders(w)
	saved, ok := api.loadCrossMaterial(w, req)
	if !ok {
		return
	}
	snapA, ok := api.loadCrossSide(w, saved.Request.A, "a")
	if !ok {
		return
	}
	snapB, ok := api.loadCrossSide(w, saved.Request.B, "b")
	if !ok {
		return
	}
	fresh, err := crosscheck.Build(saved.Request, snapA, snapB)
	if err != nil {
		problem(w, http.StatusBadRequest, err.Error())
		return
	}
	drift := crosscheck.Diff(saved, fresh)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":       saved.ID,
		"ok":       len(drift) == 0,
		"drift":    drift,
		"material": fresh,
	})
}

func (api API) crossCheckCSV(w http.ResponseWriter, req *http.Request) {
	viewHeaders(w)
	material, ok := api.loadCrossMaterial(w, req)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename="+material.ID+"-cross-check.csv")
	if err := evidence.WriteCrossCheckCSV(w, material); err != nil {
		slog.Warn("stream cross-check csv", "id", material.ID, "error", err)
	}
}

func (api API) loadCrossMaterial(w http.ResponseWriter, req *http.Request) (crosscheck.Material, bool) {
	id := req.PathValue("id")
	material, err := api.checks.Load(id)
	if errors.Is(err, crosscheck.ErrNotFound) {
		problem(w, http.StatusNotFound, err.Error())
		return crosscheck.Material{}, false
	}
	if err != nil {
		archiveError(w, err)
		return crosscheck.Material{}, false
	}
	return material, true
}

func (api API) loadCrossSide(w http.ResponseWriter, ref crosscheck.Ref, label string) (archive.Snapshot, bool) {
	if !ingest.ValidKey(ref.ShowID) {
		problem(w, http.StatusBadRequest, "cross-check side "+label+": invalid show id")
		return archive.Snapshot{}, false
	}
	snap, err := api.store.Load(ref.ShowID)
	if errors.Is(err, archive.ErrMissing) {
		problem(w, http.StatusNotFound, "cross-check side "+label+": show archive "+ref.ShowID+" does not exist")
		return archive.Snapshot{}, false
	}
	if err != nil {
		archiveError(w, err)
		return archive.Snapshot{}, false
	}
	return snap, true
}
