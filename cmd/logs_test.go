package cmd

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrintLogs_FormatsEntries(t *testing.T) {
	body := strings.NewReader(`[
		{"timestamp":"2026-04-13T10:00:00Z","level":"INFO","message":"agent started"},
		{"timestamp":"2026-04-13T10:00:01Z","level":"ERROR","message":"connection failed"},
		{"timestamp":"2026-04-13T10:00:02Z","level":"WARN","message":"retry attempt 1"}
	]`)

	var buf bytes.Buffer
	if _, err := printLogs(&buf, body); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, "2026-04-13T10:00:00Z INFO agent started") {
		t.Errorf("missing INFO line in output:\n%s", out)
	}
	if !strings.Contains(out, "2026-04-13T10:00:01Z ERROR connection failed") {
		t.Errorf("missing ERROR line in output:\n%s", out)
	}
	if !strings.Contains(out, "2026-04-13T10:00:02Z WARN retry attempt 1") {
		t.Errorf("missing WARN line in output:\n%s", out)
	}
}

func TestPrintLogs_EmptyLevelDefaultsToInfo(t *testing.T) {
	body := strings.NewReader(`[{"timestamp":"2026-04-13T10:00:00Z","level":"","message":"no level set"}]`)

	var buf bytes.Buffer
	if _, err := printLogs(&buf, body); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(buf.String(), "INFO no level set") {
		t.Errorf("expected INFO fallback in output:\n%s", buf.String())
	}
}

func TestPrintLogs_NoTimestampOmitsIt(t *testing.T) {
	body := strings.NewReader(`[{"timestamp":"","level":"INFO","message":"no timestamp"}]`)

	var buf bytes.Buffer
	if _, err := printLogs(&buf, body); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(buf.String(), "INFO no timestamp") {
		t.Errorf("expected line without timestamp in output:\n%s", buf.String())
	}
}

func TestPrintLogs_EmptyArrayPrintsNothing(t *testing.T) {
	var buf bytes.Buffer
	page, err := printLogs(&buf, strings.NewReader(`[]`))
	require.NoError(t, err)
	assert.Equal(t, logPage{}, page)
	assert.Empty(t, buf.String(), "the caller writes the empty-result hint to stderr")
}

func TestPrintLogs_InvalidJSON(t *testing.T) {
	body := strings.NewReader(`not json`)
	var buf bytes.Buffer
	if _, err := printLogs(&buf, body); err == nil {
		t.Fatal("expected error for invalid JSON, got nil")
	}
}

func TestPrintLogs_DescribesThePage(t *testing.T) {
	body := strings.NewReader(`[
		{"timestamp":"2026-04-13T10:00:00.25Z","level":"INFO","message":"first"},
		{"timestamp":"","level":"INFO","message":"no timestamp"},
		{"timestamp":"2026-04-13T12:00:00+02:00","level":"INFO","message":"in another zone"},
		{"timestamp":"2026-04-13T10:30:00Z","level":"INFO","message":"latest"},
		{"timestamp":"2026-04-13T09:59:00Z","level":"INFO","message":"oldest, out of order"}
	]`)
	var buf bytes.Buffer
	page, err := printLogs(&buf, body)
	require.NoError(t, err)
	assert.Equal(t, 5, page.Count)
	assert.True(t, page.Oldest.Equal(time.Date(2026, 4, 13, 9, 59, 0, 0, time.UTC)), "oldest is %s", page.Oldest)
	assert.True(t, page.Latest.Equal(time.Date(2026, 4, 13, 10, 30, 0, 0, time.UTC)), "latest is %s", page.Latest)
}
