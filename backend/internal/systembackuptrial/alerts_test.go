package systembackuptrial

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestBackupAlertConditions(t *testing.T) {
	v := backupOverview{LastSuccess: 200, LastFailure: 100, RecentSuccess: 1, Retained: 1}
	plan := backupSchedule{Last: 150, LastStatus: "missed"}
	cap := &volumeCapacity{UsedPercent: 39}
	if got := activeAlerts(v, plan, cap, 40); got != (backupAlerts{}) {
		t.Fatal(got)
	}
	cap.UsedPercent = 40
	v.LastFailure, plan.Last = 300, 400
	want := backupAlerts{Failed: true, Skipped: true, Storage: "low", Used: 40, Warning: 40}
	if got := activeAlerts(v, plan, cap, 40); got != want {
		t.Fatal(got)
	}
	plan.LastStatus, plan.LastTask = "running", "new"
	if got := activeAlerts(v, plan, nil, 40); got.Skipped || got.Storage != "unknown" {
		t.Fatal(got)
	}
	v.LastSuccess = 500
	if got := activeAlerts(v, plan, cap, 41); got != (backupAlerts{}) {
		t.Fatal(got)
	}
	v.RecentSuccess = 0
	if got := activeAlerts(v, plan, cap, 0); got.Freshness != "overdue" || got.Storage != "unknown" {
		t.Fatal(got)
	}
	v.Retained = 0
	if got := activeAlerts(v, plan, cap, 80); got.Freshness != "empty" {
		t.Fatal(got)
	}
	if got := activeAlerts(backupOverview{}, plan, cap, 80); got.Freshness != "never" {
		t.Fatal(got)
	}
}

func TestBackupAlertTransitions(t *testing.T) {
	var m alertMonitor
	var events []string
	report := func(format string, args ...any) { events = append(events, fmt.Sprintf(format, args...)) }
	m.observe(&backupAlerts{}, nil, report)
	low := &backupAlerts{Storage: "low", Used: 80, Warning: 80}
	m.observe(low, nil, report)
	low.Used++
	m.observe(low, nil, report)
	for range 2 {
		m.observe(nil, errors.New("private details"), report)
	}
	m.observe(low, nil, report)
	m.observe(&backupAlerts{}, nil, report)
	m.observe(&backupAlerts{}, nil, report)
	if len(events) != 4 || !strings.Contains(events[0], "used_pct=80") || !strings.Contains(events[1], "unavailable=true") || !strings.Contains(events[2], "unavailable=false") || !strings.Contains(events[3], `storage=""`) || strings.Contains(strings.Join(events, ""), "private") {
		t.Fatal(events)
	}
}

func TestTaskAlertTransitions(t *testing.T) {
	var m alertMonitor
	var events []string
	report := func(format string, args ...any) { events = append(events, fmt.Sprintf(format, args...)) }
	for _, a := range []backupAlerts{{Pending: true, Archives: 2}, {}, {target: true, Restore: "reset_unknown"}, {target: true}} {
		m.observe(&a, nil, report)
		m.observe(&a, nil, report)
	}
	if len(events) != 4 || !strings.Contains(events[0], "archive_issues=2") || !strings.Contains(events[1], "pending=false") || !strings.Contains(events[2], "reset_unknown") || !strings.Contains(events[3], `issue=""`) {
		t.Fatal(events)
	}
}

func TestBackupAlertsDisabled(t *testing.T) {
	s := New(func(string) string { return "" })
	if a, err := s.readAlerts(t.Context()); a != nil || err != nil {
		t.Fatal(a, err)
	}
	s, _ = scheduleService(t)
	s.env = func(key string) string {
		if strings.HasSuffix(key, "RUNTIME_BACKUP_ID") {
			return "active"
		}
		return ""
	}
	if a, err := s.readAlerts(t.Context()); a != nil || err != nil {
		t.Fatal(a, err)
	}
}
