package osupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloud-guild/webproxied-agent/internal/command"
)

const maxStateFile = 4 << 20

type helperInfo struct {
	version int
	manager string
}

func (m *Manager) read(name string) (string, bool, error) {
	f, err := os.Open(filepath.Join(m.StateDir, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxStateFile))
	return string(data), err == nil, err
}

func (m *Manager) helper() (helperInfo, bool, error) {
	text, ok, err := m.read("helper")
	if err != nil || !ok {
		return helperInfo{}, false, err
	}

	values := fields(text)
	version, err := strconv.Atoi(values["version"])
	if err != nil {
		return helperInfo{}, false, fmt.Errorf("helper の形が正しくありません")
	}

	return helperInfo{version: version, manager: values["manager"]}, true, nil
}

func (m *Manager) readRun(ctx context.Context) (*Run, error) {
	run, text, err := m.parseRun()
	if err != nil || run == nil {
		return nil, err
	}
	bootID := fields(text)["boot_id"]

	switch run.State {
	case stateRunning:
		if m.sameBoot(bootID) && m.unitActive(ctx) {
			return run, nil
		}
		again, latest, err := m.parseRun()
		if err != nil {
			return nil, err
		}
		if latest != text {
			return again, nil
		}
		run.State, run.Error = stateFailed, ptr("interrupted")
	case stateRebooting:
		if !m.sameBoot(bootID) {
			run.State, run.Rebooted, run.RebootRequired = stateSucceeded, true, ptr(false)
			run.ServicesNeedRestart = &[]string{}
			break
		}
		if run.FinishedAt != nil {
			if at, err := time.Parse(time.RFC3339, *run.FinishedAt); err == nil && m.Now().Sub(at) > rebootWithin {
				run.State = stateSucceeded
			}
		}
	}

	return run, nil
}

func (m *Manager) parseRun() (*Run, string, error) {
	for range 3 {
		text, ok, err := m.read("run")
		if err != nil || !ok {
			return nil, "", err
		}
		run, err := m.details(text)
		if err != nil {
			return nil, "", err
		}
		again, _, err := m.read("run")
		if err != nil {
			return nil, "", err
		}
		if again == text {
			return run, text, nil
		}
	}

	return nil, "", errors.New("状態が続けて変わっています")
}

func (m *Manager) details(text string) (*Run, error) {
	v := fields(text)
	if !idPattern.MatchString(v["id"]) || v["state"] == "" {
		return nil, errors.New("状態の形が正しくありません")
	}

	run := &Run{
		ID: v["id"], Action: v["action"], State: v["state"],
		StartedAt: optional(v["started_at"]), FinishedAt: optional(v["finished_at"]),
		Error: optional(v["error"]), Warning: optional(v["warning"]),
	}
	if code, err := strconv.Atoi(v["exit_code"]); err == nil {
		run.ExitCode = &code
	}
	if v["reboot_required"] != "" {
		run.RebootRequired = ptr(v["reboot_required"] == "1")
	}

	packages, _, err := m.read("run.packages")
	if err != nil {
		return nil, err
	}
	changes := []Change{}
	for _, row := range rows(packages, 3) {
		if len(changes) == maxPackages {
			run.Truncated = true
			break
		}
		changes = append(changes, Change{Name: row[0], From: optional(row[1]), To: optional(row[2])})
	}
	run.Packages = &changes

	for name, list := range map[string]**[]string{
		"run.services": &run.ServicesNeedRestart, "run.services_restarted": &run.ServicesRestarted, "run.services_failed": &run.ServicesFailed,
	} {
		services, ok, err := m.read(name)
		if err != nil {
			return nil, err
		}
		if ok {
			names := strings.Fields(clean(services))
			names = names[:min(len(names), maxServices)]
			*list = &names
		}
	}

	output, _, err := m.read("run.log")
	if err != nil {
		return nil, err
	}
	run.Log = ptr(tail(clean(output), maxLog))

	return run, nil
}

func (m *Manager) readAvailable() (*Available, error) {
	text, ok, err := m.read("available")
	if err != nil || !ok {
		return nil, err
	}
	head, body, _ := strings.Cut(text, "\n")
	checkedAt, ok := strings.CutPrefix(head, "checked_at=")
	if !ok {
		return nil, errors.New("一覧の形が正しくありません")
	}

	out := &Available{CheckedAt: checkedAt}
	list := []Candidate{}
	security, known := 0, true
	for _, row := range rows(body, 4) {
		out.Count++
		c := Candidate{Name: row[0], From: optional(row[1]), To: optional(row[2])}
		switch row[3] {
		case "1":
			security++
			c.Security = ptr(true)
		case "0":
			c.Security = ptr(false)
		default:
			known = false
		}
		if len(list) == maxPackages {
			out.Truncated = true
			continue
		}
		list = append(list, c)
	}
	if known {
		out.SecurityCount = &security
	}
	out.Packages = &list

	return out, nil
}

func (m *Manager) sameBoot(id string) bool {
	data, err := os.ReadFile(m.BootIDPath)
	return err != nil || strings.TrimSpace(string(data)) == id
}

func (m *Manager) unitActive(ctx context.Context) bool {
	out, err := m.Run(ctx, command.Options{Limit: 1 << 10}, "systemctl", "show", "--property=ActiveState", "--value", Unit)
	if err != nil {
		return true
	}
	switch strings.TrimSpace(string(out)) {
	case "inactive", "failed":
		return false
	}
	return true
}

func fields(text string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			out[name] = clean(value)
		}
	}
	return out
}

func rows(text string, columns int) [][]string {
	var out [][]string
	for _, line := range strings.Split(text, "\n") {
		if row := strings.Split(line, "\t"); len(row) == columns && row[0] != "" {
			for i := range row {
				row[i] = tail(clean(row[i]), 256)
			}
			out = append(out, row)
		}
	}
	return out
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r >= 0x7f && r < 0xa0 || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
}

func tail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	s = s[len(s)-limit:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}
