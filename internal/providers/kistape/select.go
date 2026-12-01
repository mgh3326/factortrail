package kistape

import "sort"

// MaxSelection is the most buy-board symbols the board quotes.
const MaxSelection = 5

// Candidate is one buy-board row with its stored rank. The caller takes these
// from the latest KR run's buy board; a row without a stored rank is not a
// candidate.
type Candidate struct {
	Symbol string
	Name   string
	Rank   int
}

// SelectionRow is one buy-board row in rank order. Selected rows carry the
// board's quotes; every other row carries LabelNotSubscribed and, by
// construction, no price.
type SelectionRow struct {
	Symbol   string
	Name     string
	Rank     int
	Selected bool
	Label    string
}

// Select picks at most limit symbols that the mirror carries, in stored-rank
// order, and marks every other candidate 구독 안 됨. The mirror set is keyed by
// symbol. A limit of zero or less means MaxSelection.
func Select(candidates []Candidate, mirrored map[string]bool, limit int) []SelectionRow {
	if limit <= 0 {
		limit = MaxSelection
	}
	rows := make([]SelectionRow, 0, len(candidates))
	for _, candidate := range candidates {
		rows = append(rows, SelectionRow{
			Symbol: candidate.Symbol,
			Name:   candidate.Name,
			Rank:   candidate.Rank,
			Label:  LabelNotSubscribed,
		})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Rank != rows[j].Rank {
			return rows[i].Rank < rows[j].Rank
		}
		return rows[i].Symbol < rows[j].Symbol
	})
	selected := 0
	for i := range rows {
		if selected >= limit {
			break
		}
		if !mirrored[rows[i].Symbol] {
			continue
		}
		rows[i].Selected = true
		rows[i].Label = ""
		selected++
	}
	return rows
}
