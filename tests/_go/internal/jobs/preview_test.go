package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"piped/internal/store"
)

func TestSchedulePreviewRequiresAuthorityAndBoundsImpossibleExpressions(t *testing.T) {
	service, _, actor, _ := jobHarness(t)
	if _, err := service.PreviewSchedule(context.Background(), store.Actor{}, "* * * * *"); !errors.Is(err, store.ErrUnauthorized) {
		t.Fatal("anonymous caller received schedule preview", err)
	}
	if _, err := service.PreviewSchedule(context.Background(), actor, "invalid"); !errors.Is(err, ErrInput) {
		t.Fatal("invalid cron accepted", err)
	}
	started := time.Now()
	if preview, err := service.PreviewSchedule(context.Background(), actor, "0 0 31 FEB *"); err != nil || len(preview.Occurrences) != 0 {
		t.Fatal("impossible calendar date produced an occurrence", preview, err)
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("impossible schedule exceeded its bounded preview budget")
	}
}

func TestServerTimezoneDisplaysUTCAndSignedHalfHourOffsets(t *testing.T) {
	original := time.Local
	defer func() { time.Local = original }()
	for _, tc := range []struct {
		location *time.Location
		expected string
	}{
		{time.UTC, "UTC"},
		{time.FixedZone("Fixture", 19800), "Fixture (UTC+05:30)"},
		{time.FixedZone("Fixture", -19800), "Fixture (UTC-05:30)"},
		{time.FixedZone("Local", -18000), "Local (UTC-05:00)"},
	} {
		time.Local = tc.location
		if got := ServerTimezone(); got != tc.expected {
			t.Fatal("server timezone lost its sign, minutes, or UTC identity", got, tc.expected)
		}
	}
}

func TestPreviewCancellationCannotReturnPartialOccurrences(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	preview, err := previewSchedule(ctx, "* * * * *", time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC))
	if !errors.Is(err, ErrInput) || len(preview.Occurrences) != 0 {
		t.Fatal("cancelled preview returned partial or usable schedule", preview, err)
	}
}
