package main

// Go mirrors of Sonarr's SABnzbd models, src/NzbDrone.Core/Download/Clients/
// Sabnzbd (develop, December 2026; Radarr's are the same). Field names are
// the C# names or their [JsonProperty] names, and each type decodes the way
// Newtonsoft.Json fills the C# type: names match case-insensitively,
// unknown fields are skipped, a number or numeric string fills an int or a
// decimal, null in a non-nullable value type is an error, and an enum is a
// name or a number.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var versionRegex = regexp.MustCompile(`(?P<major>\d+)\.(?P<minor>\d+)\.(?P<patch>\d+|x)`)

type SabnzbdJsonError struct {
	Status csString
	Error  csString
}

func (e SabnzbdJsonError) Failed() bool {
	s := strings.TrimSpace(string(e.Status))
	return s != "" && strings.EqualFold(s, "false")
}

type SabnzbdAddResponse struct {
	Status csBool
	Ids    []csString `json:"nzo_ids"`
}

type SabnzbdVersionResponse struct {
	Version csString
}

type SabnzbdConfigResponse struct {
	Config SabnzbdConfig
}

type SabnzbdConfig struct {
	Misc       SabnzbdConfigMisc
	Categories []SabnzbdCategory
	Servers    []any
	Sorters    []SabnzbdSorter
}

type SabnzbdConfigMisc struct {
	Complete_dir             csString
	Tv_categories            []csString
	Enable_tv_sorting        csBool
	Movie_categories         []csString
	Enable_movie_sorting     csBool
	Date_categories          csStringArray
	Enable_date_sorting      csBool
	Pre_check                csBool
	History_retention        csString
	History_retention_option csString
	History_retention_number csInt
}

type SabnzbdCategory struct {
	Priority csInt
	PP       csString
	Name     csString
	Script   csString
	Dir      csString
	// FullPath is computed by GetCategories, never read from JSON.
	FullPath string `json:"-"`
}

type SabnzbdSorter struct {
	Name            csString `json:"name"`
	Order           csInt    `json:"order"`
	Min_size        csString `json:"min_size"`
	Multipart_label csString `json:"multipart_label"`
	Sort_string     csString `json:"sort_string"`
	Sort_cats       []csString
	Sort_type       []csInt
	Is_active       csBool `json:"is_active"`
}

type SabnzbdFullStatusResponse struct {
	Status SabnzbdFullStatus
}

type SabnzbdFullStatus struct {
	CompleteDir csString `json:"completedir"`
}

type SabnzbdQueueResponse struct {
	SabnzbdJsonError
	Queue SabnzbdQueue
}

type SabnzbdQueue struct {
	DefaultRootFolder csString `json:"my_home"`
	Paused            csBool
	Items             []SabnzbdQueueItem `json:"slots"`
}

type SabnzbdQueueItem struct {
	Status     SabnzbdDownloadStatus
	Index      csInt
	Timeleft   sabnzbdQueueTime
	Size       csDecimal `json:"mb"`
	Title      csString  `json:"filename"`
	Priority   SabnzbdPriority
	Category   csString  `json:"cat"`
	Sizeleft   csDecimal `json:"mbleft"`
	Percentage csInt
	Id         string `json:"nzo_id"`
}

type SabnzbdHistoryResponse struct {
	SabnzbdJsonError
	History SabnzbdHistory
}

type SabnzbdHistory struct {
	Paused csBool
	Items  []SabnzbdHistoryItem `json:"slots"`
}

type SabnzbdHistoryItem struct {
	FailMessage  csString `json:"fail_message"`
	Size         csInt    `json:"bytes"`
	Category     csString
	NzbName      csString `json:"nzb_name"`
	DownloadTime csInt    `json:"download_time"`
	Storage      string
	Status       SabnzbdDownloadStatus
	Id           string   `json:"nzo_id"`
	Title        csString `json:"name"`
}

// SabnzbdDownloadStatus is the C# enum, which has no converter: a name
// (any case) or a number, and anything else fails the whole reply.
type SabnzbdDownloadStatus string

var downloadStatuses = []string{"Grabbing", "Queued", "Paused", "Checking", "Downloading", "QuickCheck", "Verifying", "Repairing", "Fetching", "Extracting", "Moving", "Running", "Completed", "Failed", "Deleted", "Propagating"}

func (s *SabnzbdDownloadStatus) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case string:
		for _, name := range downloadStatuses {
			if strings.EqualFold(name, v) {
				*s = SabnzbdDownloadStatus(name)
				return nil
			}
		}
	case float64:
		if i := int(v); float64(i) == v && i >= 0 && i < len(downloadStatuses) {
			*s = SabnzbdDownloadStatus(downloadStatuses[i])
			return nil
		}
	}
	return fmt.Errorf("SabnzbdDownloadStatus: cannot convert %s", b)
}

// SabnzbdPriority uses SabnzbdPriorityTypeConverter: Enum.TryParse of the
// value's text, and Normal (0) when that fails. A null value throws.
type SabnzbdPriority int

const PriorityHigh SabnzbdPriority = 1

var priorities = map[string]SabnzbdPriority{"default": -100, "paused": -2, "low": -1, "normal": 0, "high": 1, "force": 2}

func (p *SabnzbdPriority) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return fmt.Errorf("SabnzbdPriority: null")
	}
	s := strings.Trim(string(b), `"`)
	if v, ok := priorities[strings.ToLower(s)]; ok && s == strings.TrimSpace(s) {
		*p = v
		return nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		*p = SabnzbdPriority(n)
		return nil
	}
	*p = 0
	return nil
}

// sabnzbdQueueTime is SabnzbdQueueTimeConverter: H:M:S or D:H:M:S.
type sabnzbdQueueTime time.Duration

func (t *sabnzbdQueueTime) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("timeleft: %w", err)
	}
	var n []int
	for part := range strings.SplitSeq(s, ":") {
		i, err := strconv.Atoi(part)
		if err != nil {
			return fmt.Errorf("timeleft %q: %w", s, err)
		}
		n = append(n, i)
	}
	switch len(n) {
	case 4:
		*t = sabnzbdQueueTime(time.Duration((n[0]*24+n[1])*3600+n[2]*60+n[3]) * time.Second)
	case 3:
		*t = sabnzbdQueueTime(time.Duration(n[0]*3600+n[1]*60+n[2]) * time.Second)
	default:
		return fmt.Errorf("expected either 0:0:0:0 or 0:0:0 format, but received: %s", s)
	}
	return nil
}

func (t sabnzbdQueueTime) String() string { return time.Duration(t).String() }

// csString is a C# string: null stays null (""), and a number or bool is
// its text.
type csString string

func (s *csString) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case nil:
		*s = ""
	case string:
		*s = csString(v)
	case float64, bool:
		*s = csString(bytes.Trim(b, `"`))
	default:
		return fmt.Errorf("string: cannot convert %s", b)
	}
	return nil
}

// csInt is a C# int or long: an integral number or integer string.
type csInt int64

func (i *csInt) UnmarshalJSON(b []byte) error {
	s := string(b)
	if s == "null" {
		return fmt.Errorf("int: null")
	}
	n, err := strconv.ParseInt(strings.Trim(s, `"`), 10, 64)
	if err != nil {
		return fmt.Errorf("int: cannot convert %s", s)
	}
	*i = csInt(n)
	return nil
}

// csDecimal is a C# decimal: a number or numeric string.
type csDecimal float64

func (d *csDecimal) UnmarshalJSON(b []byte) error {
	s := string(b)
	if s == "null" {
		return fmt.Errorf("decimal: null")
	}
	f, err := strconv.ParseFloat(strings.Trim(s, `"`), 64)
	if err != nil {
		return fmt.Errorf("decimal: cannot convert %s", s)
	}
	*d = csDecimal(f)
	return nil
}

// csBool is a C# bool: true or false, their strings, or an integer.
type csBool bool

func (v *csBool) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	switch {
	case strings.EqualFold(s, "true"):
		*v = true
	case strings.EqualFold(s, "false"):
		*v = false
	default:
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return fmt.Errorf("bool: cannot convert %s", b)
		}
		*v = n != 0
	}
	return nil
}

// csStringArray is SabnzbdStringArrayConverter: a string or null becomes a
// one-element array.
type csStringArray []csString

func (a *csStringArray) UnmarshalJSON(b []byte) error {
	if b[0] == '[' {
		var s []csString
		err := json.Unmarshal(b, &s)
		*a = s
		return err
	}
	var s csString
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("expected array: %w", err)
	}
	*a = csStringArray{s}
	return nil
}

// deserialize is Json.Deserialize<T>.
func deserialize(body string, v any) error {
	if err := json.Unmarshal([]byte(body), v); err != nil {
		return fmt.Errorf("deserialize %T: %w in %s", v, err, body)
	}
	return nil
}

// checkForError is SabnzbdProxy.CheckForError: JSON with status false, or
// plain text starting with "error", is an error.
func checkForError(body string) error {
	var e SabnzbdJsonError
	if json.Unmarshal([]byte(body), &e) != nil {
		if strings.HasPrefix(strings.ToLower(body), "error") {
			return fmt.Errorf("error response received from SABnzbd: %s", strings.Replace(body, "error: ", "", 1))
		}
		return nil
	}
	if e.Failed() {
		return fmt.Errorf("error response received from SABnzbd: %s", e.Error)
	}
	return nil
}
