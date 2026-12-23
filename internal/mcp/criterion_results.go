package mcp

import (
	"context"

	"github.com/mgh3326/factortrail/internal/criterionresults"
)

// CriterionResultsReader computes a criterion's per-version results.
// criterionresults.Reader is the one the board's criterion page reads through.
type CriterionResultsReader interface {
	Read(context.Context, criterionresults.Query) (criterionresults.Results, error)
}

type criterionResultsIn struct {
	Key     string `json:"key"`
	Version int    `json:"version,omitempty" jsonschema:"Version number. Omit for every version."`
	Period  string `json:"period,omitempty" jsonschema:"all (default), month (this KST month) or quarter (this and the two KST months before)."`
}

const criterionResultsDescription = "Read what happened under each version of one saved criterion; nothing is stored. " +
	"practice counts the top-down practice plans saved against the version by outcome, with average_r, the mean R after cost of the filled and exited ones. " +
	"journal sums the operator's journal entries saved against it: count, win_rate, average_r and, per currency, P&L. " +
	"unknown_r and unknown_pnl count rows without the value; they are never taken as zero, and a value with nothing to average is null. " +
	"mock sums AT mock round trips whose strategy_id is the version's: status ok with numbers, no_runner ('no runner yet': AT holds none for that strategy_id) " +
	"or unavailable (AT was not read). Neither of the last two means zero fills. " +
	"period places practice plans by saved_at and journal entries and mock round trips by when they closed, or opened while open. " +
	"changes lists the rule fields that differ from the version before."

func criterionResultsTool(reader CriterionResultsReader, owner string) tool {
	return criterionTool("criterion_results", criterionResultsDescription, true, "",
		func(ctx context.Context, in criterionResultsIn) (criterionresults.Results, error) {
			return reader.Read(ctx, criterionresults.Query{Owner: owner, Key: in.Key, Version: in.Version, Period: in.Period})
		})
}
