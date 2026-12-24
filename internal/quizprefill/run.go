// Package quizprefill warms the stored bars the quiz page reads.
package quizprefill

import (
	"context"
	"errors"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

const retryPause = 60 * time.Second

var ErrQuestions = errors.New("quiz questions could not be read")

type Options struct {
	DryRun     bool
	Pause      time.Duration
	MaxWindows int
	// Resume is the window to start at; the zero Token starts at the first.
	Resume Token
}

type Runner struct {
	Questions Questions
	Source    chartapi.Source
	Now       func() time.Time
	Wait      func(context.Context, time.Duration) error
	// Progress is called once for each window that sent a filling request.
	Progress func(symbol string, interval chartapi.Interval)
}

type Report struct {
	DryRun           bool `json:"dry_run"`
	Questions        int  `json:"questions"`
	SkippedQuestions int  `json:"skipped_questions"`
	// NoFillQuestions counts questions whose chart reads direct bars.
	NoFillQuestions int    `json:"no_fill_questions"`
	Truncated       bool   `json:"truncated"`
	Stopped         string `json:"stopped"`
	// Next is the token of the first window a stopped run has not finished
	// with, and empty once the run went through everything.
	Next   string         `json:"next"`
	Series []SeriesReport `json:"series"`
}

type SeriesReport struct {
	Symbol     string            `json:"symbol"`
	Interval   chartapi.Interval `json:"interval"`
	Windows    int               `json:"windows"`
	Stored     int               `json:"stored"`
	ToFill     *int              `json:"to_fill,omitempty"`
	Filled     int               `json:"filled"`
	Unfinished int               `json:"unfinished"`
	Failed     int               `json:"failed"`
	Skipped    int               `json:"skipped"` // before the resume token
	NotReached int               `json:"not_reached"`
	Inserted   int               `json:"inserted"`
	Unstored   int               `json:"unstored"`
	WriteMode  string            `json:"write_mode"`
}

func (r Report) Failed() bool {
	if r.Stopped == "cancelled" {
		return true
	}
	for _, s := range r.Series {
		if s.Failed != 0 {
			return true
		}
	}
	return false
}

type outcome int

const (
	windowFailed outcome = iota
	windowStored
	windowToFill
	windowFilled
	windowUnfinished
	skipSeries
)

func (r Runner) Run(ctx context.Context, opts Options) (report Report, err error) {
	// Until a window is worked on, the run goes on from where it was asked to.
	report = Report{DryRun: opts.DryRun, Next: opts.Resume.String(), Series: []SeriesReport{}}
	defer func() {
		if ctx.Err() != nil {
			report.Stopped = "cancelled"
		}
	}()

	plan, err := r.plan(ctx, &report)
	if err != nil {
		if ctx.Err() != nil {
			return report, nil
		}
		return report, ErrQuestions
	}
	for i := range plan {
		p := &plan[i]
		s := SeriesReport{Symbol: p.key.symbol, Interval: p.key.interval, Windows: len(p.windows)}
		for s.Skipped < len(p.windows) && compareTokens(p.token(s.Skipped), opts.Resume) < 0 {
			s.Skipped++
		}
		p.windows = p.windows[s.Skipped:]
		s.NotReached = len(p.windows)
		if opts.DryRun {
			s.ToFill = new(int)
		}
		report.Series = append(report.Series, s)
	}

	filling, consecutiveFailures := 0, 0
	failingSince := ""
	for i, p := range plan {
		s := &report.Series[i]
		for j, w := range p.windows {
			here := p.token(j).String()
			if ctx.Err() != nil {
				report.Next = here
				return report, nil
			}
			q := chartapi.Query{Market: p.key.series.Market, Venue: p.key.series.Venue,
				Symbol: p.key.series.Symbol, Interval: p.key.interval, From: w.from, To: w.until}
			attempted := false
			result := r.attempt(ctx, opts, q, s, &attempted)
			if result == windowFailed && ctx.Err() == nil && r.Wait(ctx, retryPause) == nil {
				result = r.attempt(ctx, opts, q, s, &attempted)
			}
			if attempted {
				filling++
				if r.Progress != nil {
					r.Progress(s.Symbol, s.Interval)
				}
			}
			if ctx.Err() != nil {
				report.Next = here
				return report, nil
			}
			if result != skipSeries {
				s.NotReached--
				switch result {
				case windowStored:
					s.Stored++
				case windowToFill:
					(*s.ToFill)++
				case windowFilled:
					s.Filled++
				case windowUnfinished:
					s.Unfinished++
				case windowFailed:
					s.Failed++
				}
				if result == windowFailed {
					if consecutiveFailures == 0 {
						failingSince = here
					}
					consecutiveFailures++
					if consecutiveFailures == 3 {
						report.Stopped, report.Next = "failures", failingSince
						return report, nil
					}
				} else {
					consecutiveFailures = 0
				}
			}
			if attempted && filling == opts.MaxWindows {
				report.Stopped, report.Next = "max_windows", tokenAfter(plan, i, j)
				return report, nil
			}
			if result == skipSeries {
				break
			}
		}
	}
	report.Next = ""
	return report, nil
}

// attempt probes storage, optionally fills once, then verifies storage after
// the regular pause. A retry starts with a fresh probe of the same window.
func (r Runner) attempt(ctx context.Context, opts Options, q chartapi.Query, s *SeriesReport, attempted *bool) outcome {
	q.NoFill = true
	probe, err := r.read(ctx, q)
	if err != nil {
		return windowFailed
	}
	switch probe.WriteMode {
	case "write", "dry", "shadow":
		s.WriteMode = probe.WriteMode
	default:
		s.WriteMode = ""
	}
	if fillFailed(probe) {
		return windowFailed
	}
	if missingClosed(q, probe, r.Now()) == 0 {
		// Stored means complete before this run asked for anything.
		if *attempted {
			return windowFilled
		}
		return windowStored
	}
	if opts.DryRun {
		return windowToFill
	}
	if probe.WriteMode != "write" {
		return skipSeries
	}

	if ctx.Err() != nil {
		return windowFailed
	}
	q.NoFill = false
	*attempted = true
	filled, fillErr := r.read(ctx, q)
	s.Inserted += filled.Inserted
	if r.Wait(ctx, opts.Pause) != nil {
		return windowFailed
	}
	q.NoFill = true
	stored, err := r.read(ctx, q)
	if fillErr != nil || err != nil || filled.WriteError || stored.WriteError {
		return windowFailed
	}
	missing := missingClosed(q, stored, r.Now())
	switch {
	case missing == 0:
		return windowFilled
	case filled.Continuing:
		// Still running, also when the request gave up waiting (timeout).
		return windowUnfinished
	case fillFailed(filled) || fillFailed(stored):
		return windowFailed
	case filled.Fill == chartapi.FillPartial:
		return windowUnfinished
	case filled.Fill == chartapi.FillOK || filled.Fill == chartapi.FillNone:
		// None: fillwire holds a row for every slot, a never closed one too.
		s.Unstored += missing
		return windowFilled
	default:
		return windowFailed
	}
}

func (r Runner) read(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	if err := ctx.Err(); err != nil {
		return chartapi.Response{}, err
	}
	return r.Source.Bars(ctx, q)
}

func fillFailed(resp chartapi.Response) bool {
	switch resp.Fill {
	case chartapi.FillTimeout, chartapi.FillRateLimited, chartapi.FillBusy, chartapi.FillErrorState, chartapi.FillUnavailable:
		return true
	}
	return resp.WriteError
}

// missingClosed counts the slots of q that are past their settlement deadline
// and not stored as final. A newer slot counts on neither side.
func missingClosed(q chartapi.Query, resp chartapi.Response, now time.Time) int {
	step := time.Minute
	if q.Interval == chartapi.Interval1d {
		step = 24 * time.Hour
	}
	end := q.To
	// The slot opened at t is settled once t+FinalAfterOpen has passed.
	if settled := now.UTC().Add(-chartapi.FinalAfterOpen(q.Interval)).Truncate(step).Add(step); settled.Before(end) {
		end = settled
	}
	if !end.After(q.From) {
		return 0
	}
	present := make(map[time.Time]struct{}, len(resp.Bars))
	for _, b := range resp.Bars {
		at := b.Time.UTC()
		if at.Before(q.From) || !at.Before(end) || !at.Truncate(step).Equal(at) {
			continue
		}
		switch b.Status {
		case chartapi.StatusConfirmed, chartapi.StatusNoTrade:
			present[at] = struct{}{}
		}
	}
	return int(end.Sub(q.From)/step) - len(present)
}
