package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	dto "github.com/prometheus/client_model/go"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/observability"
	"github.com/vantageedge/backend/internal/repository"
	"github.com/vantageedge/backend/pkg/logger"
)

func TestObserveCountsRequest(t *testing.T) {
	g := &Gateway{metrics: observability.NewMetrics("test")}
	tenant := uuid.New()
	route := &models.Route{ID: uuid.New()}
	r := httptest.NewRequest(http.MethodGet, "/x", nil)

	g.observe(tenant, route, r, http.StatusTooManyRequests, time.Millisecond)
	g.observe(tenant, route, r, http.StatusTooManyRequests, time.Millisecond)

	var m dto.Metric
	if err := g.metrics.RequestsTotal.WithLabelValues(tenant.String(), route.ID.String(), "GET", "429").Write(&m); err != nil {
		t.Fatal(err)
	}
	if got := m.GetCounter().GetValue(); got != 2 {
		t.Fatalf("requests_total{status=429} = %v, want 2", got)
	}
}

func TestUnknownTenantSkipsAnalytics(t *testing.T) {
	g := &Gateway{}
	g.logRequest(uuid.Nil, nil, httptest.NewRequest(http.MethodGet, "/x", nil), http.StatusNotFound, 0, false, false, "")
	if g.logsDropped.Load() != 0 {
		t.Fatal("unknown tenant entered analytics accounting")
	}
}

type requestBatchRecorder struct {
	repository.RequestLogRepository
	batches chan []models.RequestLog
}

func (r requestBatchRecorder) CreateBatch(_ context.Context, batch []models.RequestLog) error {
	r.batches <- batch
	return nil
}

func TestRequestLogQueueIsBounded(t *testing.T) {
	recorder := requestBatchRecorder{batches: make(chan []models.RequestLog, 16)}
	g := &Gateway{repos: &repository.Repository{Request: recorder}, logScheduled: true}
	req := httptest.NewRequest(http.MethodGet, "/long/"+strings.Repeat("x", 1000), nil)
	id := uuid.New()
	for range maxPendingRequestLogs + 1 {
		g.logRequest(id, nil, req, http.StatusOK, time.Millisecond, false, false, "public")
	}
	if g.logsDropped.Load() != 1 {
		t.Fatalf("expected a capacity drop, got %d", g.logsDropped.Load())
	}
	g.flushRequestLogs()
	if batch := <-recorder.batches; len(batch) != requestLogBatchSize || len(batch[0].Path) > 500 {
		t.Fatalf("unexpected batch size or path length: %d, %d", len(batch), len(batch[0].Path))
	}
}

func TestDrainRequestLogsFlushesMultipleBatchesAndRejectsLateEvents(t *testing.T) {
	recorder := requestBatchRecorder{batches: make(chan []models.RequestLog, 2)}
	g := &Gateway{repos: &repository.Repository{Request: recorder}}
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	id := uuid.New()
	for range requestLogBatchSize + 1 {
		g.logRequest(id, nil, req, http.StatusOK, time.Millisecond, false, false, "")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := g.DrainRequestLogs(ctx); err != nil {
		t.Fatal(err)
	}
	if len(recorder.batches) != 2 {
		t.Fatalf("got %d batches, want 2", len(recorder.batches))
	}
	if first, second := <-recorder.batches, <-recorder.batches; len(first) != requestLogBatchSize || len(second) != 1 {
		t.Fatalf("got batch sizes %d and %d", len(first), len(second))
	}
	g.logRequest(id, nil, req, http.StatusOK, time.Millisecond, false, false, "")
	if got := g.logsDropped.Load(); got != 1 {
		t.Fatalf("got %d dropped entries, want 1", got)
	}
}

type blockedRequestBatchWriter struct {
	repository.RequestLogRepository
	started chan struct{}
}

func (w blockedRequestBatchWriter) CreateBatch(ctx context.Context, _ []models.RequestLog) error {
	close(w.started)
	<-ctx.Done()
	return ctx.Err()
}

func TestDrainRequestLogsHonorsDeadline(t *testing.T) {
	writer := blockedRequestBatchWriter{started: make(chan struct{})}
	g := &Gateway{repos: &repository.Repository{Request: writer}, logger: logger.New("error", "json")}
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	id := uuid.New()
	for range requestLogBatchSize + 1 {
		g.logRequest(id, nil, req, http.StatusOK, time.Millisecond, false, false, "")
	}
	select {
	case <-writer.started:
	case <-time.After(time.Second):
		t.Fatal("writer did not start")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := g.DrainRequestLogs(ctx); err != context.DeadlineExceeded {
		t.Fatalf("got %v, want deadline exceeded", err)
	}
	wait, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	if err := g.DrainRequestLogs(wait); err != nil {
		t.Fatal(err)
	}
	if got := g.logsDropped.Load(); got != requestLogBatchSize+1 {
		t.Fatalf("got %d dropped entries, want %d", got, requestLogBatchSize+1)
	}
}
