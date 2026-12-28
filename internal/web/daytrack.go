package web

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/scott/xpost/internal/store"
)

// The desktop day panel is one local civil day, midnight to the next
// midnight, drawn at a fixed 15-minute scale and scrolled horizontally.
// A post's x is elapsed time from local midnight, so a daylight-saving
// jump shortens or lengthens the track and a repeated hour is two
// different places. Colors stay in CSS; the CSP forbids style attributes.

const (
	dayPxNum   = 64 // pixels per 15 minutes (256 an hour)
	dayPxDen   = 15
	dayWinW    = dayPxNum // the reservation hatch is exactly 15 minutes wide
	dayPad     = 480      // room past midnight so a late chip and its hint are not clipped
	dayAxisH   = 28
	dayRowH    = 52
	dayChipMin = 96
	dayChipMax = 150
	dayRunePx  = 7
)

func dayX(mins float64) int {
	return int(math.Round(mins * dayPxNum / dayPxDen))
}

// dayChipW is the label chip's width. It is not the reservation: a chip
// never stretches to stand in for a longer post.
func dayChipW(label string) int {
	w := 16 + len([]rune(label))*dayRunePx
	if w < dayChipMin {
		w = dayChipMin
	}
	if w > dayChipMax {
		w = dayChipMax
	}
	return w
}

func dayLabelPx(s string) int { return len([]rune(s)) * dayRunePx }

// conflictNote is the warning drawn beside a conflict chip. width is that
// text, including the Move link, so the row reserves it.
func conflictNote(it *schedItem) (text, link string, width int) {
	if it.LI && it.GapNote != "" {
		text = it.GapNote
		width = dayLabelPx(text)
		if it.MoveHref != "" {
			link = "Move to " + it.MoveShrt
			width += dayLabelPx(" " + link)
		}
		return text, link, width
	}
	text = fmt.Sprintf("%d min %s %s. Needs %d.", it.GapMin, it.GapRel, it.GapRef, schedWin)
	width = dayLabelPx(text)
	if it.MoveHref != "" {
		link = "Move to " + it.Move
		width += dayLabelPx(" " + link)
	}
	return text, link, width
}

func dayLaneH(rows int) int {
	if rows < 1 {
		rows = 1
	}
	return 20 + rows*dayRowH
}

func dayWinY(row int) int  { return 10 + row*dayRowH }
func dayChipY(row int) int { return dayWinY(row) + 4 }

func dayHourLabel(t time.Time) string {
	h := t.Hour()
	suf := "AM"
	if h >= 12 {
		suf = "PM"
	}
	h12 := h % 12
	if h12 == 0 {
		h12 = 12
	}
	return fmt.Sprintf("%d %s", h12, suf)
}

type dayTick struct {
	X             int
	Label, Anchor string
	Hour          bool
}

type dayCard struct {
	ID                                int64
	X, Min, WinY, WinW                int
	ChipX, ChipY, ChipW, TextX, TextY int
	Cls, Fill, Href, Label, Title     string
	Clip                              string
	Ghost                             bool
}

type dayNote struct {
	X, Y       int
	Text, Link string
	Href       string
}

type dayBracket struct{ X1, X2, Y1, Y2 int }

type dayGap struct{ X1, X2, Y int }

type dayLane struct {
	Acct       store.Account
	Rows, H, Y int
	Cards      []dayCard
	Notes      []dayNote
	Brackets   []dayBracket
	Gaps       []dayGap
}

type dayView struct {
	Title, Sub, Foot, Zone, Date string
	NowLabel, AtLabel, GoHref    string
	PxNum, PxDen                 int
	Span, Noon, NowMin, NowX     int
	W, H                         int
	Start, NowUnix               int64
	Today, Demo, Empty, ShowNow  bool
	Focus                        bool
	FocusMin                     int
	MovedID                      int64
	MovedOff                     bool
	Ticks                        []dayTick
	Lanes                        []dayLane
}

// buildDay lays out the selected local day. now is the server clock.
// goHref is where "Go to today" lands.
func buildDay(day *schedDay, accts []store.Account, loc *time.Location, now time.Time, demo bool, goHref string) dayView {
	start, err := time.ParseInLocation("2006-01-02", day.Date, loc)
	if err != nil {
		start = time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
	}
	end := start.AddDate(0, 0, 1)
	span := int(end.Sub(start) / time.Minute)
	noon := time.Date(start.Year(), start.Month(), start.Day(), 12, 0, 0, 0, loc)
	clock := now.In(loc).Format("3:04 PM")
	v := dayView{
		Title: day.Label + " · full day · " + loc.String(),
		Sub:   "15-minute grid. Hatched window is the 15-minute reservation. Chip is the post label only.",
		Foot:  "Full local day, midnight to midnight. Account labels stay put while you scroll.",
		Zone:  loc.String(), Date: day.Date, GoHref: goHref,
		PxNum: dayPxNum, PxDen: dayPxDen,
		Span: span, Noon: int(math.Round(noon.Sub(start).Minutes())),
		NowMin: int(math.Round(now.Sub(start).Minutes())),
		W:      dayX(float64(span)) + dayPad,
		Start:  start.Unix(), NowUnix: now.Unix(),
		Today: day.Date == now.In(loc).Format("2006-01-02"),
		Demo:  demo, Empty: len(day.items) == 0,
	}
	if demo {
		v.NowLabel, v.AtLabel = "Example now "+clock, "At example now"
	} else {
		v.NowLabel, v.AtLabel = "Now "+clock, "At now"
	}
	if !now.Before(start) && now.Before(end) {
		v.ShowNow = true
		v.NowX = dayX(now.Sub(start).Minutes())
	}
	v.Ticks = dayTicks(start, end)
	y := dayAxisH
	for _, a := range accts {
		lane := layoutLane(day, a, start)
		shiftLane(&lane, y)
		lane.Y = y
		y += lane.H
		v.Lanes = append(v.Lanes, lane)
	}
	v.H = y
	return v
}

type rawTick struct {
	T          time.Time
	X          int
	Clock, Off string
	Min        int
}

func dayTicks(start, end time.Time) []dayTick {
	var raw []rawTick
	for t, n := start, 0; !t.After(end) && n < 200; t, n = t.Add(15*time.Minute), n+1 {
		raw = append(raw, rawTick{T: t, X: dayX(t.Sub(start).Minutes()), Clock: t.Format("3:04 PM"), Off: t.Format("MST"), Min: t.Minute()})
	}
	// The same clock face with two offsets is a repeated hour (fall back).
	// Midnight at each end of a short or long day shares a face too, but
	// those are a day apart and stay "12 AM".
	amb := make([]bool, len(raw))
	for i := range raw {
		for j := range raw {
			if i == j || raw[i].Clock != raw[j].Clock || raw[i].Off == raw[j].Off {
				continue
			}
			if absDur(raw[i].T.Sub(raw[j].T)) < 3*time.Hour {
				amb[i] = true
			}
		}
	}
	out := make([]dayTick, len(raw))
	for i, tk := range raw {
		label := ""
		switch {
		case amb[i] && (tk.Min == 0 || tk.Min == 30):
			label = tk.Clock + " " + tk.Off
		case tk.Min == 0:
			label = dayHourLabel(tk.T)
		case tk.Min == 30:
			label = ":30"
		}
		anchor := "middle"
		if i == 0 {
			anchor = "start"
		} else if i == len(raw)-1 {
			anchor = "end"
		}
		out[i] = dayTick{X: tk.X, Label: label, Anchor: anchor, Hour: tk.Min == 0}
	}
	return out
}

type placed struct{ x, w int }

func layoutLane(day *schedDay, a store.Account, start time.Time) dayLane {
	lane := dayLane{Acct: a}
	var mine []*schedItem
	for _, it := range day.items {
		if it.Acct == a.Handle {
			mine = append(mine, it)
		}
	}
	slices.SortFunc(mine, func(p, q *schedItem) int {
		if c := p.At.Compare(q.At); c != 0 {
			return c
		}
		if p.ID < q.ID {
			return -1
		}
		if p.ID > q.ID {
			return 1
		}
		return 0
	})
	var rows [][]placed
	place := func(x, w, minRow int) int {
		for r := minRow; ; r++ {
			if r == len(rows) {
				rows = append(rows, nil)
			}
			ok := true
			for _, s := range rows[r] {
				if x < s.x+s.w && s.x < x+w {
					ok = false
					break
				}
			}
			if ok {
				rows[r] = append(rows[r], placed{x, w})
				return r
			}
		}
	}
	rowOf := map[int64]int{}
	xOf := map[int64]int{}
	for _, it := range mine {
		label := it.Time + " · " + it.Short
		cw := dayChipW(label)
		x := dayX(it.At.Sub(start).Minutes())
		extra := 0
		noteText, noteLink := "", ""
		if it.Conflict {
			var nw int
			noteText, noteLink, nw = conflictNote(it)
			extra = 8 + nw
		}
		span := dayWinW
		if s := 4 + cw + extra; s > span {
			span = s
		}
		r := place(x, span+8, 0)
		rowOf[it.ID] = r
		xOf[it.ID] = x
		chipX, chipY := x+4, dayChipY(r)
		card := dayCard{
			ID: it.ID, X: x, Min: int(math.Round(it.At.Sub(start).Minutes())),
			WinY: dayWinY(r), WinW: dayWinW, ChipX: chipX, ChipY: chipY, ChipW: cw,
			TextX: chipX + 8, TextY: chipY + 19,
			Cls: it.Cls, Fill: it.Fill, Href: fmt.Sprintf("/drafts/%d", it.ID),
			Label: label, Title: schedAcct(it.Acct, "") + " " + it.Time + " " + it.Status + ": " + it.Preview,
			Clip: fmt.Sprintf("dcp%d", it.ID),
		}
		lane.Cards = append(lane.Cards, card)
		if it.Conflict {
			note := dayNote{X: chipX + cw + 8, Y: chipY + 18, Text: noteText}
			if noteLink != "" {
				note.Link, note.Href = noteLink, it.MoveHref
			}
			lane.Notes = append(lane.Notes, note)
		}
	}
	for _, it := range mine {
		if !it.Conflict || it.NbID == 0 {
			continue
		}
		nr, ok := rowOf[it.NbID]
		if !ok || nr == rowOf[it.ID] {
			continue
		}
		upper, lower := nr, rowOf[it.ID]
		x1, x2 := xOf[it.NbID], xOf[it.ID]
		if upper > lower {
			upper, lower = lower, upper
		}
		if x1 > x2 {
			x1, x2 = x2, x1
		}
		y1, y2 := dayWinY(upper)+37, dayWinY(lower)-1
		if y2 > y1 {
			lane.Brackets = append(lane.Brackets, dayBracket{X1: x1, X2: x2, Y1: y1, Y2: y2})
		}
	}
	for _, it := range mine {
		if !it.Conflict || it.MoveAt.IsZero() {
			continue
		}
		label := it.Move + " · Next free"
		cw := dayChipW(label)
		x := dayX(it.MoveAt.Sub(start).Minutes())
		r := place(x, cw+8, rowOf[it.ID]+1)
		chipY := dayChipY(r)
		lane.Cards = append(lane.Cards, dayCard{
			X: x, ChipX: x, ChipY: chipY, ChipW: cw, TextX: x + 8, TextY: chipY + 19,
			Cls: "gh", Href: it.MoveHref, Label: label, Ghost: true,
			Title: "Next free slot for @" + it.Acct + ": " + it.Move,
			Clip:  fmt.Sprintf("dcpg%d", it.ID),
		})
	}
	n := len(rows)
	if n < 1 {
		n = 1
	}
	lane.Rows = n
	lane.H = dayLaneH(n)
	if a.Network == store.NetworkLinkedIn {
		var xs []int
		for _, it := range mine {
			if it.Conflict {
				xs = append(xs, xOf[it.ID])
			}
		}
		if len(xs) >= 2 {
			x1, x2 := xs[0], xs[0]
			for _, x := range xs[1:] {
				if x < x1 {
					x1 = x
				}
				if x > x2 {
					x2 = x
				}
			}
			lane.Gaps = append(lane.Gaps, dayGap{X1: x1, X2: x2 + dayWinW, Y: lane.H - 8})
			lane.H += 48
		}
	}
	return lane
}

func shiftLane(lane *dayLane, dy int) {
	for i := range lane.Cards {
		c := &lane.Cards[i]
		c.WinY += dy
		c.ChipY += dy
		c.TextY += dy
	}
	for i := range lane.Notes {
		lane.Notes[i].Y += dy
	}
	for i := range lane.Brackets {
		lane.Brackets[i].Y1 += dy
		lane.Brackets[i].Y2 += dy
	}
	for i := range lane.Gaps {
		lane.Gaps[i].Y += dy
	}
}
