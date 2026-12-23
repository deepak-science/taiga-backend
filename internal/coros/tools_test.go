package coros_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"gitea.deepak.science/deepak/taiga/internal/coros"
	"gitea.deepak.science/deepak/taiga/internal/metrics"
	"gitea.deepak.science/deepak/taiga/internal/testsupport"
)

var calledTools = []string{"querySportRecords", "queryActivityFitFileDownloadUrls", "queryActivitySummary"}

// toolGauges reads taiga_source_tool_available by tool name.
func toolGauges(t *testing.T) map[string]float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	require.NoError(t, err)
	got := map[string]float64{}
	for _, f := range families {
		if f.GetName() != "taiga_source_tool_available" {
			continue
		}
		for _, m := range f.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			require.Equal(t, coros.Kind, labels["kind"])
			got[labels["tool"]] = m.GetGauge().GetValue()
		}
	}
	return got
}

func TestOpeningChecksTheToolsAreThere(t *testing.T) {
	fake := testsupport.NewFakeCOROS(t)
	svc, client, token := signIn(t, fake)
	ctx := context.Background()

	session, err := svc.Open(ctx, client, token)
	require.NoError(t, err)
	session.Close()
	gauges := toolGauges(t)
	for _, name := range calledTools {
		assert.Equal(t, 1.0, gauges[name], name)
	}
	assert.Len(t, gauges, len(calledTools), "only the tools taiga calls are labelled")

	fake.RemoveTool("querySportRecords")
	_, err = svc.Open(ctx, client, token)
	require.ErrorIs(t, err, coros.ErrToolMissing)
	assert.NotErrorIs(t, err, coros.ErrAuthorization, "a missing tool is no reason to connect again")
	assert.Contains(t, err.Error(), "querySportRecords")
	gauges = toolGauges(t)
	assert.Equal(t, 0.0, gauges["querySportRecords"])
	assert.Equal(t, 1.0, gauges["queryActivitySummary"])
	assert.Len(t, gauges, len(calledTools))

	// Back again, back to 1.
	fake.SetToolSchema("querySportRecords", nil)
	session, err = svc.Open(ctx, client, token)
	require.NoError(t, err)
	session.Close()
	assert.Equal(t, 1.0, toolGauges(t)["querySportRecords"])
}

func TestAMissingDetailToolCostsOnlyTheFigures(t *testing.T) {
	fake := testsupport.NewFakeCOROS(t)
	svc, client, token := signIn(t, fake)
	ctx := context.Background()
	fake.Add(testsupport.FakeActivity{ID: "481919417381322856", SportType: 100, Name: "Outdoor Run", Start: day.Add(-time.Hour), End: day, File: []byte("fit")})
	fake.RemoveTool("queryActivitySummary")

	session, err := svc.Open(ctx, client, token)
	require.NoError(t, err, "listing and files still work")
	defer session.Close()
	assert.Equal(t, 0.0, toolGauges(t)["queryActivitySummary"])
	listed, err := session.List(ctx, day.AddDate(0, 0, -1), day.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, listed, 1)

	_, err = session.Detail(ctx, listed[0])
	require.ErrorIs(t, err, coros.ErrToolMissing)
	assert.Contains(t, err.Error(), "queryActivitySummary")
	assert.Zero(t, fake.DetailCalls, "a tool known to be gone isn't called")
}

func TestAChangedSchemaIsLogged(t *testing.T) {
	logs := testsupport.CaptureLogs(t)
	fake := testsupport.NewFakeCOROS(t)
	svc, client, token := signIn(t, fake)
	ctx := context.Background()
	open := func() {
		t.Helper()
		session, err := svc.Open(ctx, client, token)
		require.NoError(t, err)
		session.Close()
	}

	open()
	for _, name := range calledTools {
		assert.Contains(t, logs.String(), "the input schema of "+name+" hashes to ", "the first sight is the baseline")
	}
	before := logs.String()
	open()
	assert.Equal(t, before, logs.String(), "the same schemas log nothing")

	fake.SetToolSchema("querySportRecords", map[string]any{"type": "object", "properties": map[string]any{"sportType": map[string]any{"type": "integer"}}})
	open()
	added := strings.TrimPrefix(logs.String(), before)
	assert.Contains(t, added, "the input schema of querySportRecords changed: hash ")
	assert.Equal(t, 1, strings.Count(added, "input schema"), "only the changed tool is logged: %s", added)
}
