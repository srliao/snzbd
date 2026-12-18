package sabnzbd

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine"
)

type addReply struct {
	Status bool     `json:"status"`
	NzoIDs []string `json:"nzo_ids"`
}

// addFile takes the NZB from the "name" or "nzbfile" upload. An invalid NZB
// is {"status": false, "nzo_ids": []}, as in SABnzbd.
func (h *handler) addFile(r *http.Request) (any, error) {
	data, filename, err := upload(r)
	if err != nil {
		return nil, err
	}
	name := r.Form.Get("nzbname")
	if name == "" {
		name = strings.TrimSuffix(filename, filepath.Ext(filename))
	}
	id, _, err := h.eng.Add(r.Context(), data, engine.AddInput{
		Name:     name,
		Category: r.Form.Get("cat"),
		Priority: priority(r.Form.Get("priority")),
		Source:   job.SourceArr,
	})
	if errors.Is(err, engine.ErrInvalidNZB) {
		return addReply{NzoIDs: []string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	return addReply{Status: true, NzoIDs: []string{string(id)}}, nil
}

func upload(r *http.Request) ([]byte, string, error) {
	if r.MultipartForm != nil {
		for _, field := range []string{"name", "nzbfile"} {
			if fhs := r.MultipartForm.File[field]; len(fhs) > 0 && fhs[0].Filename != "" {
				f, err := fhs[0].Open()
				if err != nil {
					return nil, "", err
				}
				defer func() { _ = f.Close() }()
				data, err := io.ReadAll(f)
				return data, filepath.Base(fhs[0].Filename), err
			}
		}
	}
	return nil, "", badRequest(msgNoValue)
}

// SABnzbd's priorities. Default (-100) means "the category's", and
// categories here have none, so it is stored as Normal.
const (
	prioDefault = -100
	prioPaused  = -2
	prioForce   = 2
)

var priorityNames = map[int]string{-2: "Paused", -1: "Low", 0: "Normal", 1: "High", 2: "Force"}

func priority(s string) int {
	p, err := strconv.Atoi(s)
	if err != nil || p == prioDefault || p < prioPaused || p > prioForce {
		return 0
	}
	return p
}

type queueReply struct {
	Queue queue `json:"queue"`
}

type queue struct {
	CacheArt        string      `json:"cache_art"`
	CacheSize       string      `json:"cache_size"`
	Diskspace1      string      `json:"diskspace1"`
	Diskspace1Norm  string      `json:"diskspace1_norm"`
	Diskspace2      string      `json:"diskspace2"`
	Diskspace2Norm  string      `json:"diskspace2_norm"`
	Diskspacetotal1 string      `json:"diskspacetotal1"`
	Diskspacetotal2 string      `json:"diskspacetotal2"`
	Finish          int         `json:"finish"`
	FinishAction    *string     `json:"finishaction"`
	HaveQuota       bool        `json:"have_quota"`
	HaveWarnings    string      `json:"have_warnings"`
	KBPerSec        string      `json:"kbpersec"`
	LeftQuota       string      `json:"left_quota"`
	Limit           int         `json:"limit"`
	MB              string      `json:"mb"`
	MBLeft          string      `json:"mbleft"`
	NoOfSlots       int         `json:"noofslots"`
	NoOfSlotsTotal  int         `json:"noofslots_total"`
	PauseInt        string      `json:"pause_int"`
	Paused          bool        `json:"paused"`
	PausedAll       bool        `json:"paused_all"`
	Quota           string      `json:"quota"`
	Size            string      `json:"size"`
	SizeLeft        string      `json:"sizeleft"`
	Slots           []queueSlot `json:"slots"`
	Speed           string      `json:"speed"`
	SpeedLimit      string      `json:"speedlimit"`
	SpeedLimitAbs   string      `json:"speedlimit_abs"`
	Start           int         `json:"start"`
	Status          string      `json:"status"`
	TimeLeft        string      `json:"timeleft"`
	Version         string      `json:"version"`
}

type queueSlot struct {
	AvgAge       string   `json:"avg_age"`
	Cat          string   `json:"cat"`
	DirectUnpack *string  `json:"direct_unpack"`
	Filename     string   `json:"filename"`
	Index        int      `json:"index"`
	Labels       []string `json:"labels"`
	MB           string   `json:"mb"`
	MBLeft       string   `json:"mbleft"`
	MBMissing    string   `json:"mbmissing"`
	NzoID        string   `json:"nzo_id"`
	Password     string   `json:"password"`
	Percentage   string   `json:"percentage"`
	Priority     string   `json:"priority"`
	Script       string   `json:"script"`
	Size         string   `json:"size"`
	SizeLeft     string   `json:"sizeleft"`
	Status       string   `json:"status"`
	TimeAdded    int64    `json:"time_added"`
	TimeLeft     string   `json:"timeleft"`
	UnpackOpts   string   `json:"unpackopts"`
}

// queue lists the jobs still to download. Jobs in post-processing are in
// the history, as in SABnzbd.
func (h *handler) queue(r *http.Request) (any, error) {
	views, err := h.eng.Jobs(r.Context(), engine.Filter{})
	if err != nil {
		return nil, err
	}
	st := h.eng.Status()
	paused := len(st.PauseReasons) > 0
	now := time.Now()
	var (
		slots       []queueSlot
		size, left  int64
		downloading bool
	)
	total := 0
	for _, v := range views {
		if v.State != job.Queued && v.State != job.Downloading {
			continue
		}
		total++
		downloading = downloading || v.State == job.Downloading
		if !matchCategory(r, v.Category) {
			continue
		}
		rem := max(v.Size-v.Downloaded, 0)
		size += v.Size
		left += rem
		slots = append(slots, queueSlot{
			AvgAge:     fmt.Sprintf("%dd", int(now.Sub(v.Added).Hours()/24)),
			Cat:        v.Category,
			Filename:   v.Name,
			Index:      len(slots),
			Labels:     []string{},
			MB:         mb(v.Size),
			MBLeft:     mb(rem),
			MBMissing:  "0.00",
			NzoID:      string(v.ID),
			Percentage: strconv.Itoa(int(v.Percent)),
			Priority:   priorityNames[v.Priority],
			Script:     "None",
			Size:       units(float64(v.Size), "B"),
			SizeLeft:   units(float64(rem), "B"),
			Status:     queueStatus(v),
			TimeAdded:  v.Added.Unix(),
			TimeLeft:   timeLeft(v.TimeLeft),
			UnpackOpts: "3",
		})
	}
	n := len(slots)
	start, limit := intParam(r, "start"), intParam(r, "limit")
	slots = page(slots, start, limit)
	for i := range slots {
		slots[i].Index = start + i
	}
	free, freeGB := float64(st.FreeSpace), gb(st.FreeSpace)
	q := queue{
		CacheArt: "0", CacheSize: "0 B",
		Diskspace1: freeGB, Diskspace1Norm: units(free, ""),
		Diskspace2: freeGB, Diskspace2Norm: units(free, ""),
		Diskspacetotal1: freeGB, Diskspacetotal2: freeGB,
		HaveWarnings: "0",
		KBPerSec:     fmt.Sprintf("%.2f", float64(st.Speed)/1024),
		LeftQuota:    "0 B", Quota: "0 B",
		Limit: limit, Start: start,
		MB: mb(size), MBLeft: mb(left),
		NoOfSlots: n, NoOfSlotsTotal: total,
		PauseInt: "0", Paused: paused,
		Size: units(float64(size), "B"), SizeLeft: units(float64(left), "B"),
		Slots:      nonNil(slots),
		Speed:      units(float64(st.Speed), ""),
		SpeedLimit: "0", SpeedLimitAbs: "0",
		Status:   queueState(paused, downloading),
		TimeLeft: timeLeft(st.TimeLeft),
		Version:  version,
	}
	return queueReply{q}, nil
}

func queueStatus(v engine.JobView) string {
	switch {
	case v.Paused:
		return "Paused"
	case v.State == job.Downloading:
		return "Downloading"
	default:
		return "Queued"
	}
}

func queueState(paused, downloading bool) string {
	switch {
	case paused:
		return "Paused"
	case downloading:
		return "Downloading"
	default:
		return "Idle"
	}
}

type deleteReply struct {
	Status bool     `json:"status"`
	NzoIDs []string `json:"nzo_ids"`
}

// queueDelete deletes queued jobs. A job's incomplete folder always goes,
// so del_files changes nothing here.
func (h *handler) queueDelete(r *http.Request) (any, error) {
	ids := idList(r.Form.Get("value"))
	if len(ids) == 0 {
		return nil, badRequest(msgNoValue)
	}
	removed := []string{}
	for _, id := range ids {
		err := h.eng.Delete(r.Context(), job.ID(id))
		if errors.Is(err, engine.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		removed = append(removed, id)
	}
	return deleteReply{Status: len(removed) > 0, NzoIDs: removed}, nil
}

func idList(s string) []string {
	var ids []string
	for id := range strings.SplitSeq(s, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func matchCategory(r *http.Request, cat string) bool {
	want := r.Form.Get("category")
	return want == "" || strings.EqualFold(want, cat)
}

func intParam(r *http.Request, k string) int {
	n, err := strconv.Atoi(r.Form.Get(k))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// page applies SABnzbd's start and limit; a limit of 0 means all.
func page[T any](s []T, start, limit int) []T {
	start = min(start, len(s))
	s = s[start:]
	if limit > 0 && limit < len(s) {
		s = s[:limit]
	}
	return s
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func mb(b int64) string { return fmt.Sprintf("%.2f", float64(b)/(1<<20)) }

func gb(b uint64) string { return fmt.Sprintf("%.2f", float64(b)/(1<<30)) }

// units is SABnzbd's to_units: "0 B", "1008 KB", "3.0 MB", or "1.2 M" for
// a speed with no postfix.
func units(v float64, postfix string) string {
	const tags = " KMGTP"
	n := 0
	if v >= 1024 {
		n = min(len(tags)-1, int(math.Log2(v)/10))
	}
	decimals := 0
	if n > 1 {
		decimals = 1
	}
	scale := math.Pow(10, float64(decimals))
	v = math.Round(v/math.Pow(1024, float64(n))*scale) / scale
	if n < len(tags)-1 && v >= 1024 {
		n++
		decimals = 1
		v = math.Round(v/1024*10) / 10
	}
	if n == 0 && postfix == "" {
		return strconv.FormatFloat(v, 'f', decimals, 64)
	}
	return strconv.FormatFloat(v, 'f', decimals, 64) + " " + strings.TrimSpace(tags[n:n+1]) + postfix
}

// timeLeft is SABnzbd's format_time_left: H:MM:SS, or D:HH:MM:SS past a day.
func timeLeft(d time.Duration) string {
	s := int64(d.Seconds())
	if s <= 0 {
		return "0:00:00"
	}
	days, h, m, sec := s/86400, s/3600%24, s/60%60, s%60
	if days > 0 {
		return fmt.Sprintf("%d:%02d:%02d:%02d", days, h, m, sec)
	}
	return fmt.Sprintf("%d:%02d:%02d", h, m, sec)
}
