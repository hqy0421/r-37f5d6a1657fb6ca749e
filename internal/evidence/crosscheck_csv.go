package evidence

import (
	"encoding/csv"
	"io"
	"strconv"
	"strings"

	"languagerelay/internal/crosscheck"
	"languagerelay/internal/replay"
)

var crossCheckHeader = []string{
	"material_id", "created_at", "title", "side", "recorder_show_id", "snapshot_sha256",
	"side_segment_id", "origin_speaker", "source_language",
	"segment_start_ms", "common_elapsed_ms", "cutoff_ms",
	"demand_id", "target_language", "budget_ms", "status", "selected_id",
	"elapsed_ms", "selected_output_ms", "chain_summary", "candidate_count",
	"fault_summary", "arrived_handoff_ids", "arrived_voiced_elapsed_ms", "pending_handoffs",
}

// WriteCrossCheckCSV writes the frozen dual-recorder sheet as one row per
// side-demand. Every alignment time point is repeated on each row, so the CSV
// can be read back and recomputed from either recorder's actual clock.
func WriteCrossCheckCSV(output io.Writer, material crosscheck.Material) error {
	writer := csv.NewWriter(output)
	if err := writer.Write(crossCheckHeader); err != nil {
		return err
	}
	sides := []struct {
		label string
		side  crosscheck.Side
	}{
		{crosscheck.SideA, material.A},
		{crosscheck.SideB, material.B},
	}
	for _, entry := range sides {
		for _, result := range entry.side.Report.Results {
			if err := writer.Write(crossCheckRow(material, entry.label, entry.side, result)); err != nil {
				return err
			}
		}
	}
	writer.Flush()
	return writer.Error()
}

func crossCheckRow(material crosscheck.Material, label string, side crosscheck.Side, result replay.Result) []string {
	elapsed := ""
	if result.ElapsedMS != nil {
		elapsed = strconv.FormatInt(*result.ElapsedMS, 10)
	}
	selectedOutput := ""
	if len(result.Chain) > 0 {
		selectedOutput = strconv.FormatInt(result.Chain[len(result.Chain)-1].VoicedMS, 10)
	}
	chain := make([]string, 0, len(result.Chain))
	for _, step := range result.Chain {
		chain = append(chain, step.ID+"("+step.From+"→"+step.To+"@"+strconv.FormatInt(step.VoicedMS, 10)+")")
	}
	faults := make([]string, 0)
	for _, candidate := range result.Candidates {
		if candidate.Fault != nil {
			faults = append(faults, candidate.ID+":"+candidate.Fault.Code)
		}
	}
	arrivedIDs := make([]string, 0, len(side.Arrived))
	arrivedTimes := make([]string, 0, len(side.Arrived))
	for _, hop := range side.Arrived {
		arrivedIDs = append(arrivedIDs, hop.ID)
		arrivedTimes = append(arrivedTimes, strconv.FormatInt(hop.VoicedElapsedMS, 10))
	}
	pending := make([]string, 0, len(side.Pending))
	for _, hop := range side.Pending {
		pending = append(pending, hop.ID+"(heard+"+strconv.FormatInt(hop.HeardElapsedMS, 10)+
			"/voiced+"+strconv.FormatInt(hop.VoicedElapsedMS, 10)+")")
	}
	return []string{
		material.ID, material.CreatedAt, summaryText(material.Request.Title), label, side.Ref.ShowID,
		side.SnapshotSHA256, side.Origin.ID, summaryText(side.Origin.Speaker), side.Origin.Language,
		strconv.FormatInt(side.Timing.SegmentStartMS, 10),
		strconv.FormatInt(side.Timing.ElapsedMS, 10),
		strconv.FormatInt(side.Timing.CutoffMS, 10),
		result.Demand.ID, result.Demand.Target, strconv.FormatInt(result.Demand.BudgetMS, 10),
		result.Status, result.SelectedID, elapsed, selectedOutput,
		strings.Join(chain, "; "), strconv.Itoa(len(result.Candidates)), strings.Join(faults, "; "),
		strings.Join(arrivedIDs, "; "), strings.Join(arrivedTimes, "; "), strings.Join(pending, "; "),
	}
}
