package osupdate

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cloud-guild/webproxied-agent/internal/command"
)

const (
	RequestDir = "/opt/webproxied-agent/os-update"
	StateDir   = "/var/lib/webproxied-agent-os-update"
	Unit       = "webproxied-agent-os-update.service"

	maxPackages  = 500
	maxServices  = 50
	maxLog       = 8 << 10
	maxExclude   = 50
	maxAhead     = 24 * time.Hour
	resendAfter  = 30 * time.Second
	rebootWithin = 10 * time.Minute

	serviceHelper = 2
	restartHelper = 4

	actionRestart = "restart_services"
)

const (
	stateAccepted  = "accepted"
	stateRunning   = "running"
	stateRebooting = "rebooting"
	stateSucceeded = "succeeded"
	stateFailed    = "failed"
	stateExpired   = "expired"
	stateRejected  = "rejected"
)

var (
	idPattern      = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	excludePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+._-]{0,127}\*?$`)
	servicePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@:._\\-]{0,127}\*?$`)
	namePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@:._\\-]{0,254}$`)
)

type Report struct {
	Enabled   bool       `json:"enabled"`
	Helper    int        `json:"helper,omitempty"`
	Manager   string     `json:"manager,omitempty"`
	Error     *string    `json:"error"`
	Available *Available `json:"available"`
	Run       *Run       `json:"run"`
}

type Available struct {
	CheckedAt     string       `json:"checked_at"`
	Count         int          `json:"count"`
	SecurityCount *int         `json:"security_count"`
	Packages      *[]Candidate `json:"packages,omitempty"`
	Truncated     bool         `json:"truncated"`
}

type Candidate struct {
	Name     string  `json:"name"`
	From     *string `json:"from"`
	To       *string `json:"to"`
	Security *bool   `json:"security"`
}

type Change struct {
	Name string  `json:"name"`
	From *string `json:"from"`
	To   *string `json:"to"`
}

type Run struct {
	ID                  string    `json:"id"`
	Action              string    `json:"action"`
	State               string    `json:"state"`
	StartedAt           *string   `json:"started_at"`
	FinishedAt          *string   `json:"finished_at"`
	ExitCode            *int      `json:"exit_code"`
	Error               *string   `json:"error"`
	Warning             *string   `json:"warning"`
	Packages            *[]Change `json:"packages,omitempty"`
	Truncated           bool      `json:"truncated"`
	RebootRequired      *bool     `json:"reboot_required"`
	Rebooted            bool      `json:"rebooted"`
	ServicesNeedRestart *[]string `json:"services_need_restart"`
	ServicesRestarted   *[]string `json:"services_restarted,omitempty"`
	ServicesFailed      *[]string `json:"services_failed,omitempty"`
	Log                 *string   `json:"log,omitempty"`
}

func (r *Run) finished() bool {
	switch r.State {
	case stateSucceeded, stateFailed, stateExpired, stateRejected:
		return true
	}
	return false
}

func (r *Run) upgraded() bool {
	return r.Action == "upgrade" && (r.State == stateSucceeded || r.State == stateFailed)
}

type request struct {
	ID             string   `json:"id"`
	Action         string   `json:"action"`
	Reboot         string   `json:"reboot"`
	Exclude        []string `json:"exclude"`
	Services       []string `json:"services"`
	ServiceExclude []string `json:"service_exclude"`
	NotAfter       string   `json:"not_after"`
}

type Manager struct {
	RequestDir string
	StateDir   string
	BootIDPath string
	Run        command.Runner
	Now        func() time.Time

	local         *Run
	writtenAt     time.Time
	acked         string
	sentAvailable string
	sentUpgrade   string
	pending       *Report
	lastState     string
}

func New() *Manager {
	return &Manager{
		RequestDir: RequestDir, StateDir: StateDir, BootIDPath: "/proc/sys/kernel/random/boot_id",
		Run: command.Run, Now: time.Now,
	}
}

func (m *Manager) Report(ctx context.Context) *Report {
	rep := m.collect(ctx)
	m.pending = rep
	m.lastState = stateKey(rep)

	return rep
}

func (m *Manager) collect(ctx context.Context) *Report {
	rep := &Report{}
	helper, enabled, err := m.helper()
	if err != nil {
		rep.Error = ptr("unreadable")
		return rep
	}
	if !enabled {
		rep.Run = m.local
		return rep
	}

	rep.Enabled, rep.Helper, rep.Manager = true, helper.version, helper.manager
	run, err := m.readRun(ctx)
	if err != nil {
		log.Printf("OSの更新の状態を読めませんでした: %v", err)
		rep.Error = ptr("unreadable")
	}
	if m.local != nil && (run == nil || run.ID != m.local.ID && run.finished()) {
		run = m.local
	}
	if run != nil && run.ID == m.acked && run.finished() {
		run.Packages, run.Log = nil, nil
	}
	rep.Run = run

	available, err := m.readAvailable()
	if err != nil {
		log.Printf("更新できるパッケージの一覧を読めませんでした: %v", err)
		rep.Error = ptr("unreadable")
	}
	if available != nil && available.CheckedAt == m.sentAvailable {
		available.Packages = nil
	}
	rep.Available = available

	return rep
}

func (m *Manager) Sent() (upgraded bool) {
	if m.pending == nil {
		return false
	}
	if m.pending.Available != nil {
		m.sentAvailable = m.pending.Available.CheckedAt
	}
	if run := m.pending.Run; run != nil && run.upgraded() && run.ID != m.sentUpgrade {
		m.sentUpgrade, upgraded = run.ID, true
	}
	m.pending = nil

	return upgraded
}

func (m *Manager) Active() bool {
	return m.local != nil && m.local.State == stateAccepted ||
		strings.HasSuffix(m.lastState, " "+stateRunning) || strings.HasSuffix(m.lastState, " "+stateRebooting)
}

func (m *Manager) Changed(ctx context.Context) bool {
	return stateKey(m.collect(ctx)) != m.lastState
}

func stateKey(rep *Report) string {
	if rep.Run == nil {
		return ""
	}
	return rep.Run.ID + " " + rep.Run.State
}

func (m *Manager) Handle(ctx context.Context, raw json.RawMessage, ack string) {
	if ack != "" {
		m.acked = ack
		if m.local != nil && m.local.ID == ack && m.local.finished() {
			m.local = nil
		}
	}
	if len(raw) == 0 || string(raw) == "null" {
		if m.local != nil && m.local.State == stateAccepted {
			m.withdraw()
			m.local = nil
		}
		return
	}

	var req request
	var id struct {
		ID string `json:"id"`
	}
	err := json.Unmarshal(raw, &req)
	if err != nil {
		if json.Unmarshal(raw, &id) != nil {
			log.Print("OSの更新の依頼を読めないため、実行しません")
			return
		}
		req = request{ID: id.ID}
	}
	if !idPattern.MatchString(req.ID) {
		log.Print("OSの更新の依頼の id が正しくないため、実行しません")
		return
	}
	if req.ID == m.acked || m.local != nil && m.local.ID == req.ID && m.local.State != stateAccepted {
		return
	}

	helper, enabled, err := m.helper()
	if err != nil || !enabled {
		if err == nil {
			m.settle(req, stateRejected, "disabled")
		}
		return
	}
	run, err := m.readRun(ctx)
	if err != nil {
		return
	}
	if run != nil && run.ID == req.ID {
		m.local = nil
		return
	}

	now := m.Now()
	notAfter, valid := req.validate(now)
	switch {
	case !valid:
		m.settle(req, stateRejected, "invalid_request")
	case req.Action == actionRestart && helper.version < restartHelper:
		m.settle(req, stateRejected, "unsupported")
	case !now.Before(notAfter):
		m.withdraw()
		if run, err := m.readRun(ctx); err != nil || run != nil && run.ID == req.ID {
			return
		}
		m.settle(req, stateExpired, "")
	case run != nil && !run.finished():
	case m.local != nil && m.local.ID == req.ID && now.Sub(m.writtenAt) < resendAfter:
	default:
		if helper.version < serviceHelper {
			req.ServiceExclude = nil
		}
		if err := m.write(req, notAfter); err != nil {
			log.Printf("OSの更新の依頼を渡せませんでした: %v", err)
			return
		}
		if m.local == nil || m.local.ID != req.ID {
			log.Printf("OSの更新の依頼を渡しました（%s、依頼 %s）", req.Action, req.ID)
		}
		m.local = &Run{ID: req.ID, Action: req.Action, State: stateAccepted}
		m.writtenAt = now
	}
}

func (r *request) validate(now time.Time) (time.Time, bool) {
	notAfter, err := time.Parse(time.RFC3339, r.NotAfter)
	if err != nil || notAfter.Unix() <= 0 || notAfter.Sub(now) > maxAhead || len(r.Exclude) > maxExclude || len(r.ServiceExclude) > maxExclude || len(r.Services) > maxServices {
		return time.Time{}, false
	}
	switch r.Action {
	case "check", "upgrade":
		if r.Reboot != "never" && r.Reboot != "if_needed" || len(r.Services) > 0 {
			return time.Time{}, false
		}
	case actionRestart:
		if r.Reboot != "" || len(r.Exclude) > 0 || len(r.Services) == 0 {
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
	for _, name := range r.Services {
		if !namePattern.MatchString(name) {
			return time.Time{}, false
		}
	}
	for _, name := range r.Exclude {
		if !excludePattern.MatchString(name) {
			return time.Time{}, false
		}
	}
	for _, name := range r.ServiceExclude {
		if !servicePattern.MatchString(name) {
			return time.Time{}, false
		}
	}

	return notAfter, true
}

func (m *Manager) settle(req request, state, reason string) {
	action := req.Action
	if action != "check" && action != "upgrade" && action != actionRestart {
		action = ""
	}
	m.local = &Run{
		ID: req.ID, Action: action, State: state, FinishedAt: ptr(m.Now().UTC().Format(time.RFC3339)), Error: optional(reason),
		Packages: &[]Change{}, Log: ptr(""),
	}
	log.Printf("OSの更新の依頼を実行しません（%s %s、依頼 %s）", state, reason, req.ID)
}

func (m *Manager) write(req request, notAfter time.Time) error {
	var b strings.Builder
	b.WriteString("id=" + req.ID + "\naction=" + req.Action + "\n")
	if req.Reboot != "" {
		b.WriteString("reboot=" + req.Reboot + "\n")
	}
	b.WriteString("not_after=" + strconv.FormatInt(notAfter.Unix(), 10) + "\n")
	for _, name := range req.Exclude {
		b.WriteString("exclude=" + name + "\n")
	}
	for _, name := range req.Services {
		b.WriteString("service=" + name + "\n")
	}
	for _, name := range req.ServiceExclude {
		b.WriteString("service_exclude=" + name + "\n")
	}

	if err := os.MkdirAll(m.RequestDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(m.RequestDir, "request")
	if err := os.WriteFile(path+".new", []byte(b.String()), 0o600); err != nil {
		return err
	}

	return os.Rename(path+".new", path)
}

func (m *Manager) withdraw() {
	if err := os.Remove(filepath.Join(m.RequestDir, "request")); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("OSの更新の依頼を取り下げられませんでした: %v", err)
	}
}

func ptr[T any](v T) *T {
	return &v
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
