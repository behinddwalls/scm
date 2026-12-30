package handler_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/example/scm-server/handler/handlertest"
)

// TestTelemetry checks that one land shows up in the client's own trace with
// the storage calls under it, and in the metrics.
func TestTelemetry(t *testing.T) {
	ctx := t.Context()
	spans, reader := tracetest.NewSpanRecorder(), metric.NewManualReader()
	o := options(t)
	tracers := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	meters := metric.NewMeterProvider(metric.WithReader(reader))
	o.Controller.Tracers, o.Controller.Meters = tracers, meters
	o.Handler.Tracers, o.Handler.Meters = tracers, meters
	h := httptest.NewServer(handlertest.New(t, o))
	c := connectTo(h.URL, "writer")
	if _, err := c.UploadBlobs(ctx, connect.NewRequest(&scmv1.UploadBlobsRequest{Repo: "demo", Contents: [][]byte{nil}})); err != nil {
		t.Fatal(err)
	}
	create := func(base, path string) string {
		t.Helper()
		created, err := c.CreateChangeset(ctx, connect.NewRequest(&scmv1.CreateChangesetRequest{Repo: "demo", BaseId: base, Changes: []*scmv1.Change{file(path, nil)}}))
		if err != nil {
			t.Fatal(err)
		}
		return created.Msg.Changeset.Id
	}
	first := create("", "a")
	if _, err := c.CreateRef(ctx, connect.NewRequest(&scmv1.CreateRefRequest{Repo: "demo", Name: "main", ChangesetId: first})); err != nil {
		t.Fatal(err)
	}
	const trace = "0af7651916cd43dd8448eb211c80319c"
	land := connect.NewRequest(&scmv1.LandRequest{Repo: "demo", Ref: "main", ChangesetId: create(first, "b"), RequestId: "r"})
	land.Header().Set("Traceparent", "00-"+trace+"-b7ad6b7169203331-01")
	if _, err := c.Land(ctx, land); err != nil {
		t.Fatal(err)
	}
	if _, err := connectTo(h.URL, "mistyped").GetInfo(ctx, connect.NewRequest(&scmv1.GetInfoRequest{})); err == nil {
		t.Fatal("a wrong token was accepted")
	}
	resp, err := http.Post(h.URL+"/scm.v1.RefService/MadeUp", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	h.Close() // so that every call has ended

	var names []string
	var call, update sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		if span.SpanContext().TraceID().String() != trace {
			continue
		}
		names = append(names, span.Name())
		switch span.Name() {
		case "scm.v1.RefService/Land":
			call = span
		case "refstore.update":
			update = span
		}
	}
	if call == nil || update == nil || !slices.Contains(names, "blobstore.put") {
		t.Fatalf("the client's trace has the spans %v", names)
	}
	if update.Parent().SpanID() != call.SpanContext().SpanID() {
		t.Error("the storage call is not under the API call")
	}
	if !slices.Contains(call.Attributes(), attribute.String("scm.repo", "demo")) {
		t.Errorf("the call's span lacks the repository: %v", call.Attributes())
	}
	for _, span := range spans.Ended() {
		if strings.Contains(span.Name(), "MadeUp") {
			t.Errorf("a made-up path became the span %s", span.Name())
		}
		if span.Status().Code == codes.Error {
			t.Errorf("%s counts as failed: %v", span.Name(), span.Status())
		}
	}

	var got metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &got); err != nil {
		t.Fatal(err)
	}
	counts := map[string]uint64{}
	for _, scope := range got.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Histogram[float64]:
				count(counts, m.Name, data)
			case metricdata.Histogram[int64]:
				count(counts, m.Name, data)
			}
		}
	}
	for series, want := range map[string]uint64{
		"rpc.server.call.duration rpc.method=scm.v1.RefService/Land,rpc.system.name=connectrpc":                                       1,
		"rpc.server.call.duration rpc.method=scm.v1.ServerService/GetInfo,rpc.status_code=unauthenticated,rpc.system.name=connectrpc": 1,
		"rpc.server.call.duration rpc.method=_OTHER,rpc.status_code=unauthenticated,rpc.system.name=connectrpc":                       1,
		"scm.store.call.duration scm.store=refstore,scm.store.operation=update":                                                       1,
		"scm.land.attempts scm.land.result=landed":                                                                                    1,
	} {
		if counts[series] != want {
			t.Errorf("%s was counted %d times, want %d", series, counts[series], want)
		}
	}
	for series := range counts {
		if strings.Contains(series, "demo") || strings.Contains(series, "MadeUp") || strings.Contains(series, "error.type") {
			t.Errorf("unexpected series %s", series)
		}
	}
}

// count adds the number of measurements of each series of a metric.
func count[N int64 | float64](counts map[string]uint64, name string, data metricdata.Histogram[N]) {
	for _, point := range data.DataPoints {
		counts[name+" "+point.Attributes.Encoded(attribute.DefaultEncoder())] = point.Count
	}
}
