package sabnzbd

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/srliao/snzbd/internal/core/job"
	"github.com/srliao/snzbd/internal/engine"
)

type historyReply struct {
	History history `json:"history"`
}

type history struct {
	DaySize           string        `json:"day_size"`
	LastHistoryUpdate int64         `json:"last_history_update"`
	MonthSize         string        `json:"month_size"`
	NoOfSlots         int           `json:"noofslots"`
	PPSlots           int           `json:"ppslots"`
	Slots             []historySlot `json:"slots"`
	TotalSize         string        `json:"total_size"`
	Version           string        `json:"version"`
	WeekSize          string        `json:"week_size"`
}

type historySlot struct {
	ActionLine   string     `json:"action_line"`
	Archive      bool       `json:"archive"`
	Bytes        int64      `json:"bytes"`
	Category     string     `json:"category"`
	Completed    int64      `json:"completed"`
	DownloadTime int64      `json:"download_time"`
	Downloaded   int64      `json:"downloaded"`
	DuplicateKey string     `json:"duplicate_key"`
	FailMessage  string     `json:"fail_message"`
	Loaded       bool       `json:"loaded"`
	MD5Sum       string     `json:"md5sum"`
	Name         string     `json:"name"`
	NzbName      string     `json:"nzb_name"`
	NzoID        string     `json:"nzo_id"`
	Password     *string    `json:"password"`
	Path         string     `json:"path"`
	PostprocTime int64      `json:"postproc_time"`
	PP           string     `json:"pp"`
	Report       string     `json:"report"`
	Retry        bool       `json:"retry"`
	Script       string     `json:"script"`
	ScriptLine   string     `json:"script_line"`
	Size         string     `json:"size"`
	StageLog     []stageLog `json:"stage_log"`
	Status       string     `json:"status"`
	Storage      string     `json:"storage"`
	TimeAdded    int64      `json:"time_added"`
	URL          *string    `json:"url"`
	URLInfo      string     `json:"url_info"`
}

type stageLog struct {
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
}

// historyStatus is SABnzbd's status string for every state that shows in
// the history. A downloaded job waits for post-processing, which SABnzbd
// calls Queued.
var historyStatus = map[job.State]string{
	job.Downloaded: "Queued",
	job.Verifying:  "Verifying",
	job.Repairing:  "Repairing",
	job.Extracting: "Extracting",
	job.Moving:     "Moving",
	job.Completed:  "Completed",
	job.Failed:     "Failed",
}

// failMessages are this app's texts for each final reason. Sonarr treats
// any of them as a failed download.
var failMessages = map[job.Reason]string{
	job.ReasonMissingArticles: "Download failed - Not on your server(s)",
	job.ReasonEncrypted:       "Unpacking failed, archive requires a password",
	job.ReasonUnsafeEntry:     "Unpacking failed, unsafe entry in archive",
	job.ReasonRepairFailed:    "Repair failed, not enough repair blocks",
	job.ReasonToolFailed:      "Post-processing failed, tool error",
	job.ReasonPublishFailed:   "Moving failed",
}

// history lists jobs in post-processing first, then completed and failed
// jobs newest first, as SABnzbd does.
func (h *handler) history(r *http.Request) (any, error) {
	active, err := h.eng.Jobs(r.Context(), engine.Filter{})
	if err != nil {
		return nil, err
	}
	final, err := h.eng.Jobs(r.Context(), engine.Filter{Final: true})
	if err != nil {
		return nil, err
	}
	var slots []historySlot
	pp := 0
	for _, v := range slices.Concat(active, final) {
		st, ok := historyStatus[v.State]
		if !ok || !matchCategory(r, v.Category) {
			continue
		}
		if v.State != job.Completed && v.State != job.Failed {
			pp++
		}
		slots = append(slots, toHistorySlot(v, st))
	}
	n := len(slots)
	slots = page(slots, intParam(r, "start"), intParam(r, "limit"))
	return historyReply{history{
		DaySize: "0", MonthSize: "0", WeekSize: "0", TotalSize: "0",
		NoOfSlots: n, PPSlots: pp,
		Slots:   nonNil(slots),
		Version: version,
	}}, nil
}

func toHistorySlot(v engine.JobView, status string) historySlot {
	name := v.Name
	if v.OutputName != "" {
		name = v.OutputName
	}
	s := historySlot{
		Bytes:       v.Size,
		Category:    v.Category,
		Downloaded:  v.Downloaded,
		FailMessage: failMessages[v.Reason],
		Name:        name,
		NzbName:     v.Name + ".nzb",
		NzoID:       string(v.ID),
		PP:          "D",
		Retry:       v.State == job.Failed,
		Script:      "None",
		Size:        units(float64(v.Size), "B"),
		StageLog:    []stageLog{},
		Status:      status,
		Storage:     v.OutputPath,
		TimeAdded:   v.Added.Unix(),
	}
	if !v.Finished.IsZero() {
		s.Completed = v.Finished.Unix()
	}
	return s
}

// historyDelete deletes jobs from the history. del_files also removes a
// completed job's folder in complete/. The job is gone either way, so
// SABnzbd's archive flag changes nothing.
func (h *handler) historyDelete(r *http.Request) (any, error) {
	ids := idList(r.Form.Get("value"))
	if len(ids) == 0 {
		return nil, badRequest(msgNoValue)
	}
	var opts []engine.DeleteOption
	if boolParam(r.Form.Get("del_files")) {
		opts = append(opts, engine.WithFiles)
	}
	for _, id := range ids {
		if err := h.eng.Delete(r.Context(), job.ID(id), opts...); err != nil && !errors.Is(err, engine.ErrNotFound) {
			return nil, err
		}
	}
	return status{Status: true}, nil
}

// boolParam is SABnzbd's bool_conv: an integer, true when not zero.
func boolParam(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n != 0
}
