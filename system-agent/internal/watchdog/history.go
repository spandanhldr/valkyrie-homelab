package watchdog

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

const (
	bucketSec   = 300           // results are kept in 5-minute buckets
	keepSec     = 7 * 24 * 3600 // for a week
	keepBuckets = keepSec / bucketSec
	maxEvents   = 1000
)

type bucket struct {
	T     int64   `json:"t"`  // start
	N     int     `json:"n"`  // checks
	Fail  int     `json:"f"`  // failed checks
	Sum   float64 `json:"s"`  // response times, ms
	Timed int     `json:"tn"` // checks with a response time
	Max   float64 `json:"m"`
}

// Event is something that happened: a monitor went down or up, or an action was taken.
type Event struct {
	At   int64  `json:"at"`
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // down, up, paused, action, error
	Text string `json:"text"`
}

type history struct {
	Saved   int64                `json:"saved"`
	Buckets map[string][]bucket  `json:"buckets"`
	Events  []Event              `json:"events"` // newest first
	Runs    map[string][]*RunLog `json:"runs"`   // workflow runs per monitor, newest first
	// Last is each monitor's state when saved: after a restart a monitor that is still
	// down does not run its failure branch again (it was handled before).
	Last map[string]Last `json:"last"`
}

type Last struct {
	State string `json:"state"` // up or down
	Since int64  `json:"since"`
}

func newHistory() *history {
	return &history{Buckets: map[string][]bucket{}, Events: []Event{}, Runs: map[string][]*RunLog{}, Last: map[string]Last{}}
}

func (h *history) add(id string, at int64, ok bool, ms float64) {
	t := at - at%bucketSec
	list := h.Buckets[id]
	if len(list) == 0 || list[len(list)-1].T != t {
		list = append(list, bucket{T: t})
	}
	b := &list[len(list)-1]
	b.N++
	if !ok {
		b.Fail++
	}
	if ms > 0 {
		b.Sum += ms
		b.Timed++
		if ms > b.Max {
			b.Max = ms
		}
	}
	if len(list) > keepBuckets+12 {
		list = list[len(list)-keepBuckets:]
	}
	h.Buckets[id] = list
}

func (h *history) event(e Event) {
	h.Events = append([]Event{e}, h.Events...)
	if len(h.Events) > maxEvents {
		h.Events = h.Events[:maxEvents]
	}
}

// prune drops data older than a week and of monitors that no longer exist.
func (h *history) prune(now int64, ids map[string]bool) {
	cut := now - keepSec
	for id, list := range h.Buckets {
		if !ids[id] {
			delete(h.Buckets, id)
			continue
		}
		i := 0
		for i < len(list) && list[i].T < cut {
			i++
		}
		h.Buckets[id] = list[i:]
	}
	j := len(h.Events)
	for j > 0 && h.Events[j-1].At < cut {
		j--
	}
	h.Events = h.Events[:j]
	for id := range h.Runs {
		if !ids[id] {
			delete(h.Runs, id)
		}
	}
}

// Point is one step of a chart: the share of good checks and the response times.
type Point struct {
	T     int64   `json:"t"`
	N     int     `json:"n"`
	Up    float64 `json:"up"`     // 0..1, -1 = no checks
	AvgMS float64 `json:"avg_ms"` // 0 = not measured
	MaxMS float64 `json:"max_ms"`
}

// series sums the buckets of one monitor into steps of `step` seconds over `span`.
func (h *history) series(id string, now, span, step int64) []Point {
	start := now - span
	start -= start % step
	n := int((now - start) / step)
	if (now-start)%step != 0 {
		n++
	}
	pts := make([]Point, n)
	sums := make([]bucket, n)
	for i := range pts {
		pts[i].T = start + int64(i)*step
	}
	for _, b := range h.Buckets[id] {
		if b.T < start {
			continue
		}
		i := int((b.T - start) / step)
		if i >= n {
			continue
		}
		s := &sums[i]
		s.N += b.N
		s.Fail += b.Fail
		s.Sum += b.Sum
		s.Timed += b.Timed
		if b.Max > s.Max {
			s.Max = b.Max
		}
	}
	for i, s := range sums {
		pts[i].N = s.N
		pts[i].Up = -1
		if s.N > 0 {
			pts[i].Up = float64(s.N-s.Fail) / float64(s.N)
		}
		if s.Timed > 0 {
			pts[i].AvgMS = s.Sum / float64(s.Timed)
			pts[i].MaxMS = s.Max
		}
	}
	return pts
}

// uptime is the share of good checks since `since` (-1 if none) and the mean response time.
func (h *history) uptime(id string, since int64) (float64, float64) {
	n, fail, timed := 0, 0, 0
	sum := 0.0
	for _, b := range h.Buckets[id] {
		if b.T+bucketSec <= since {
			continue
		}
		n += b.N
		fail += b.Fail
		sum += b.Sum
		timed += b.Timed
	}
	up, avg := -1.0, 0.0
	if n > 0 {
		up = float64(n-fail) / float64(n)
	}
	if timed > 0 {
		avg = sum / float64(timed)
	}
	return up, avg
}

func (h *history) save(path string) error {
	if path == "" {
		return nil
	}
	h.Saved = time.Now().Unix()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if err := json.NewEncoder(z).Encode(h); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

func loadHistory(path string) *history {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil
	}
	h := newHistory()
	if json.NewDecoder(z).Decode(h) != nil {
		return nil
	}
	if h.Buckets == nil {
		h.Buckets = map[string][]bucket{}
	}
	if h.Events == nil {
		h.Events = []Event{}
	}
	if h.Runs == nil {
		h.Runs = map[string][]*RunLog{}
	}
	if h.Last == nil {
		h.Last = map[string]Last{}
	}
	for _, list := range h.Runs {
		for _, r := range list {
			if r.Status == "running" { // the agent stopped during the run
				r.Status, r.Ended = "cancelled", h.Saved
			}
		}
	}
	return h
}
