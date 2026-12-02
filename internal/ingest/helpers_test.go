package ingest

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	connectorv1 "github.com/NicoTF/instantmsg-mcp/gen/connector/v1"
)

func TestNewestEventTime(t *testing.T) {
	old := timestamppb.New(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC))
	newer := timestamppb.New(time.Date(2026, 1, 1, 10, 0, 5, 0, time.UTC))
	batch := []*connectorv1.Event{
		{CreatedAt: old},
		{CreatedAt: nil},
		{CreatedAt: newer},
	}
	got := newestEventTime(batch)
	want := newer.AsTime()
	if !got.Equal(want) {
		t.Fatalf("newestEventTime = %s, want %s", got, want)
	}
	if !newestEventTime(nil).IsZero() {
		t.Fatal("empty batch must return the zero time")
	}
}
