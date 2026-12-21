package updater

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestProjectRefEligible(t *testing.T) {
	t.Parallel()

	if (ProjectRef{}).Eligible() {
		t.Fatal("project without running services should not be eligible")
	}
	if !(ProjectRef{Services: []string{"web"}}).Eligible() {
		t.Fatal("project with a running service should be eligible")
	}
	if (ProjectRef{Services: []string{"web"}, Err: errors.New("bad labels")}).Eligible() {
		t.Fatal("project that failed discovery should not be eligible")
	}
}

func TestRunConvergesEligibleProjectsAndSkipsStoppedProjects(t *testing.T) {
	t.Parallel()

	backend := &fakeBackend{projects: []ProjectRef{
		{Name: "stopped"},
		{Name: "running", Services: []string{"web"}},
	}}
	reporter := &recordingReporter{}

	result, err := New(backend, reporter).Run(t.Context())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	wantCalls := []string{"discover", "open:running", "pull:running", "up:running", "prune"}
	if !slices.Equal(backend.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", backend.calls, wantCalls)
	}
	if len(result.Projects) != 2 {
		t.Fatalf("project results = %d, want 2", len(result.Projects))
	}
	if result.Projects[0].Status != ProjectSkipped || result.Projects[0].Reason != "no running services" {
		t.Fatalf("stopped result = %+v", result.Projects[0])
	}
	if result.Projects[1].Status != ProjectConverged {
		t.Fatalf("running status = %q, want %q", result.Projects[1].Status, ProjectConverged)
	}
	if !result.PruneAttempted || !result.Pruned {
		t.Fatalf("prune result = attempted:%v pruned:%v", result.PruneAttempted, result.Pruned)
	}
	wantEvents := []string{
		"start:stopped", "finish:stopped:skipped",
		"start:running", "finish:running:converged",
		"prune:start", "prune:finish:ok",
	}
	if !slices.Equal(reporter.events, wantEvents) {
		t.Fatalf("reporter events = %v, want %v", reporter.events, wantEvents)
	}
}

func TestDryRunReportsProjectsWithoutMutation(t *testing.T) {
	t.Parallel()

	discoverErr := errors.New("bad labels")
	backend := &fakeBackend{projects: []ProjectRef{
		{Name: "broken", Err: discoverErr},
		{Name: "running", Services: []string{"db", "web"}},
		{Name: "stopped"},
	}}

	result, err := New(backend, nil).DryRun(t.Context())

	if !errors.Is(err, discoverErr) {
		t.Fatalf("DryRun() error = %v, want %v", err, discoverErr)
	}
	if want := []string{"discover"}; !slices.Equal(backend.calls, want) {
		t.Fatalf("calls = %v, want %v", backend.calls, want)
	}
	wantStatuses := []ProjectStatus{ProjectFailed, ProjectPlanned, ProjectSkipped}
	if got := statuses(result.Projects); !slices.Equal(got, wantStatuses) {
		t.Fatalf("statuses = %v, want %v", got, wantStatuses)
	}
	if want := []string{"db", "web"}; !slices.Equal(result.Projects[1].Services, want) {
		t.Fatalf("planned services = %v, want %v", result.Projects[1].Services, want)
	}
	if result.PruneAttempted {
		t.Fatal("dry run attempted a prune")
	}
}

func TestDryRunStopsWhenReportingFails(t *testing.T) {
	t.Parallel()

	reportErr := errors.New("broken pipe")
	backend := &fakeBackend{projects: []ProjectRef{
		{Name: "first", Services: []string{"web"}},
		{Name: "second", Services: []string{"web"}},
	}}
	reporter := &recordingReporter{failures: map[string]error{"finish:first:planned": reportErr}}

	result, err := New(backend, reporter).DryRun(t.Context())

	if !errors.Is(err, reportErr) {
		t.Fatalf("DryRun() error = %v, want %v", err, reportErr)
	}
	if len(result.Projects) != 1 {
		t.Fatalf("project results = %d, want 1", len(result.Projects))
	}
}

func TestRunCompletesEachProjectBeforeStartingTheNext(t *testing.T) {
	t.Parallel()

	var events []string
	backend := &fakeBackend{
		projects: []ProjectRef{
			{Name: "first", Services: []string{"web"}},
			{Name: "second", Services: []string{"worker"}},
		},
		lifecycleEvents: &events,
	}
	reporter := &recordingReporter{lifecycleEvents: &events}

	result, err := New(backend, reporter).Run(t.Context())
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := statuses(result.Projects); !slices.Equal(got, []ProjectStatus{
		ProjectConverged, ProjectConverged,
	}) {
		t.Fatalf("statuses = %v", got)
	}

	wantEvents := []string{
		"start:first", "open:first", "pull:first", "up:first", "finish:first:converged",
		"start:second", "open:second", "pull:second", "up:second", "finish:second:converged",
		"prune:start", "prune", "prune:finish:ok",
	}
	if !slices.Equal(events, wantEvents) {
		t.Fatalf("lifecycle events = %v, want %v", events, wantEvents)
	}
}

func TestRunDiscoveryFailureIsFatalBeforeMutation(t *testing.T) {
	t.Parallel()

	discoverErr := errors.New("daemon unavailable")
	backend := &fakeBackend{discoverErr: discoverErr}

	result, err := New(backend, nil).Run(t.Context())
	if !errors.Is(err, discoverErr) {
		t.Fatalf("Run() error = %v, want discover error", err)
	}
	if !slices.Equal(backend.calls, []string{"discover"}) {
		t.Fatalf("calls = %v, want discovery only", backend.calls)
	}
	if len(result.Projects) != 0 || result.PruneAttempted {
		t.Fatalf("result after discovery error = %+v", result)
	}
}

func TestRunIsolatesAndAggregatesProjectFailures(t *testing.T) {
	t.Parallel()

	loadErr := errors.New("bad compose file")
	sessionErr := errors.New("progress unavailable")
	pullErr := errors.New("registry unavailable")
	upErr := errors.New("create failed")
	backend := &fakeBackend{
		projects: []ProjectRef{
			{Name: "load-fails", Services: []string{"web"}},
			{Name: "session-fails", Services: []string{"web"}},
			{Name: "pull-fails", Services: []string{"web"}},
			{Name: "up-fails", Services: []string{"web"}},
			{Name: "succeeds", Services: []string{"web"}},
		},
		openErrors: map[string]error{
			"load-fails":    fmt.Errorf("load Compose project: %w", loadErr),
			"session-fails": fmt.Errorf("create Compose progress session: %w", sessionErr),
		},
		pullErrors: map[string]error{"pull-fails": pullErr},
		upErrors:   map[string][]error{"up-fails": {upErr}},
	}

	result, err := New(backend, nil).Run(t.Context())
	for _, target := range []error{loadErr, sessionErr, pullErr, upErr} {
		if !errors.Is(err, target) {
			t.Errorf("Run() error = %v, want errors.Is(_, %v)", err, target)
		}
	}
	for _, name := range []string{"load-fails", "session-fails", "pull-fails", "up-fails"} {
		if !strings.Contains(err.Error(), "project \""+name+"\"") {
			t.Errorf("Run() error %q does not identify project %q", err, name)
		}
	}

	wantCalls := []string{
		"discover",
		"open:load-fails",
		"open:session-fails",
		"open:pull-fails", "pull:pull-fails",
		"open:up-fails", "pull:up-fails", "up:up-fails",
		"open:succeeds", "pull:succeeds", "up:succeeds",
		"prune",
	}
	if !slices.Equal(backend.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", backend.calls, wantCalls)
	}
	if got := statuses(result.Projects); !slices.Equal(got, []ProjectStatus{
		ProjectFailed, ProjectFailed, ProjectFailed, ProjectFailed, ProjectConverged,
	}) {
		t.Fatalf("statuses = %v", got)
	}
	if !result.Pruned || countCalls(backend.calls, "prune") != 1 {
		t.Fatal("pull attempts should cause exactly one final prune")
	}
}

func TestRunReportsProjectDiscoveryFailuresWithoutMutation(t *testing.T) {
	t.Parallel()

	labelErr := errors.New("inconsistent labels")
	backend := &fakeBackend{projects: []ProjectRef{
		// Services are ignored when discovery failed: the launch metadata
		// cannot be trusted.
		{Name: "broken", Status: "running(2)", Services: []string{"web"}, Err: labelErr},
		{Name: "healthy", Services: []string{"web"}},
	}}
	reporter := &recordingReporter{}

	result, err := New(backend, reporter).Run(t.Context())
	if !errors.Is(err, labelErr) {
		t.Fatalf("Run() error = %v, want discovery error", err)
	}
	if want := `project "broken": discover: inconsistent labels`; err.Error() != want {
		t.Fatalf("Run() error = %q, want %q", err, want)
	}

	wantCalls := []string{"discover", "open:healthy", "pull:healthy", "up:healthy", "prune"}
	if !slices.Equal(backend.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", backend.calls, wantCalls)
	}
	if got := statuses(result.Projects); !slices.Equal(got, []ProjectStatus{ProjectFailed, ProjectConverged}) {
		t.Fatalf("statuses = %v", got)
	}
	if !errors.Is(result.Projects[0].Err, labelErr) {
		t.Fatalf("broken project Err = %v", result.Projects[0].Err)
	}
	wantEvents := []string{
		"start:broken", "finish:broken:failed",
		"start:healthy", "finish:healthy:converged",
		"prune:start", "prune:finish:ok",
	}
	if !slices.Equal(reporter.events, wantEvents) {
		t.Fatalf("reporter events = %v, want %v", reporter.events, wantEvents)
	}
}

func TestRunDoesNotPruneWhenOnlyDiscoveryFailed(t *testing.T) {
	t.Parallel()

	backend := &fakeBackend{projects: []ProjectRef{
		{Name: "broken", Err: errors.New("list containers failed")},
	}}

	result, err := New(backend, nil).Run(t.Context())
	if err == nil {
		t.Fatal("Run() error = nil, want discovery error")
	}
	if !slices.Equal(backend.calls, []string{"discover"}) {
		t.Fatalf("calls = %v, want discovery only", backend.calls)
	}
	if result.PruneAttempted {
		t.Fatal("prune should require a pull attempt")
	}
}

func TestRunPrunesOnceWhenEveryPullFails(t *testing.T) {
	t.Parallel()

	firstPullErr := errors.New("first pull failed")
	secondPullErr := errors.New("second pull failed")
	backend := &fakeBackend{
		projects: []ProjectRef{
			{Name: "first", Services: []string{"web"}},
			{Name: "second", Services: []string{"worker"}},
		},
		pullErrors: map[string]error{
			"first":  firstPullErr,
			"second": secondPullErr,
		},
	}

	result, err := New(backend, nil).Run(t.Context())
	for _, target := range []error{firstPullErr, secondPullErr} {
		if !errors.Is(err, target) {
			t.Errorf("Run() error = %v, want errors.Is(_, %v)", err, target)
		}
	}
	if !result.PruneAttempted || !result.Pruned {
		t.Fatalf("prune result = attempted:%v pruned:%v", result.PruneAttempted, result.Pruned)
	}
	wantCalls := []string{
		"discover",
		"open:first", "pull:first",
		"open:second", "pull:second",
		"prune",
	}
	if !slices.Equal(backend.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", backend.calls, wantCalls)
	}
}

func TestRunJoinsPullAndPruneFailures(t *testing.T) {
	t.Parallel()

	pullErr := errors.New("pull failed")
	pruneErr := errors.New("prune failed")
	backend := &fakeBackend{
		projects:   []ProjectRef{{Name: "app", Services: []string{"web"}}},
		pullErrors: map[string]error{"app": pullErr},
		pruneErr:   pruneErr,
	}
	reporter := &recordingReporter{}

	result, err := New(backend, reporter).Run(t.Context())
	for _, target := range []error{pullErr, pruneErr} {
		if !errors.Is(err, target) {
			t.Errorf("Run() error = %v, want errors.Is(_, %v)", err, target)
		}
	}
	if !result.PruneAttempted || result.Pruned {
		t.Fatalf("prune result = attempted:%v pruned:%v", result.PruneAttempted, result.Pruned)
	}
	if !slices.Equal(backend.calls, []string{"discover", "open:app", "pull:app", "prune"}) {
		t.Fatalf("calls = %v", backend.calls)
	}
	if got := reporter.events[len(reporter.events)-1]; got != "prune:finish:error" {
		t.Fatalf("last reporter event = %q", got)
	}
}

func TestRunRetriesConvergenceAfterUpFailure(t *testing.T) {
	t.Parallel()

	firstUpErr := errors.New("temporary up failure")
	backend := &fakeBackend{
		projects: []ProjectRef{{Name: "app", Services: []string{"web"}}},
		upErrors: map[string][]error{"app": {firstUpErr, nil}},
	}
	service := New(backend, nil)

	if _, err := service.Run(t.Context()); !errors.Is(err, firstUpErr) {
		t.Fatalf("first Run() error = %v, want up error", err)
	}
	if _, err := service.Run(t.Context()); err != nil {
		t.Fatalf("second Run() error = %v", err)
	}

	if countCalls(backend.calls, "pull:app") != 2 || countCalls(backend.calls, "up:app") != 2 {
		t.Fatalf("calls = %v, want pull and up on both runs", backend.calls)
	}
}

func TestRunHonorsCancellationBeforeDiscovery(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	backend := &fakeBackend{}

	result, err := New(backend, nil).Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context cancellation", err)
	}
	if len(backend.calls) != 0 {
		t.Fatalf("calls = %v, want none", backend.calls)
	}
	if result.PruneAttempted {
		t.Fatal("canceled run should not prune")
	}
}

func TestRunStopsSchedulingAndSkipsPruneAfterCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	backend := &fakeBackend{
		projects: []ProjectRef{
			{Name: "first", Services: []string{"web"}},
			{Name: "second", Services: []string{"web"}},
		},
	}
	backend.afterUp = func(name string) {
		if name == "first" {
			cancel()
		}
	}

	result, err := New(backend, nil).Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context cancellation", err)
	}
	wantCalls := []string{"discover", "open:first", "pull:first", "up:first"}
	if !slices.Equal(backend.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", backend.calls, wantCalls)
	}
	if result.PruneAttempted {
		t.Fatal("canceled run should not begin pruning")
	}
}

func TestRunReportsCancellationWhenPruneSkippedAfterConvergence(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	backend := &fakeBackend{
		projects: []ProjectRef{{Name: "app", Services: []string{"web"}}},
		afterUp:  func(string) { cancel() },
	}

	result, err := New(backend, nil).Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run() error = %v, want context cancellation", err)
	}
	wantCalls := []string{"discover", "open:app", "pull:app", "up:app"}
	if !slices.Equal(backend.calls, wantCalls) {
		t.Fatalf("calls = %v, want %v", backend.calls, wantCalls)
	}
	if result.PruneAttempted {
		t.Fatal("canceled run should not begin pruning")
	}
}

func TestRunStopsWhenBackendOperationObservesCancellation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		configure func(*fakeBackend, context.CancelFunc)
		wantCalls []string
	}{
		{
			name: "during pull",
			configure: func(backend *fakeBackend, cancel context.CancelFunc) {
				backend.pullErrors = map[string]error{"first": context.Canceled}
				backend.afterPull = func(string) { cancel() }
			},
			wantCalls: []string{"discover", "open:first", "pull:first"},
		},
		{
			name: "during up",
			configure: func(backend *fakeBackend, cancel context.CancelFunc) {
				backend.upErrors = map[string][]error{"first": {context.Canceled}}
				backend.afterUp = func(string) { cancel() }
			},
			wantCalls: []string{"discover", "open:first", "pull:first", "up:first"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			backend := &fakeBackend{projects: []ProjectRef{
				{Name: "first", Services: []string{"web"}},
				{Name: "second", Services: []string{"web"}},
			}}
			test.configure(backend, cancel)

			result, err := New(backend, nil).Run(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run() error = %v, want cancellation", err)
			}
			if !slices.Equal(backend.calls, test.wantCalls) {
				t.Fatalf("calls = %v, want %v", backend.calls, test.wantCalls)
			}
			if result.PruneAttempted {
				t.Fatal("canceled run should not prune")
			}
		})
	}
}

func TestRunAggregatesObservedCancellationOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		configure func(*fakeBackend, context.CancelFunc)
		wantCalls []string
	}{
		{
			name: "during open",
			configure: func(backend *fakeBackend, cancel context.CancelFunc) {
				backend.openErrors = map[string]error{"first": context.Canceled}
				backend.afterOpen = func(string) { cancel() }
			},
			wantCalls: []string{"discover", "open:first"},
		},
		{
			name: "during pull",
			configure: func(backend *fakeBackend, cancel context.CancelFunc) {
				backend.pullErrors = map[string]error{"first": context.Canceled}
				backend.afterPull = func(string) { cancel() }
			},
			wantCalls: []string{"discover", "open:first", "pull:first"},
		},
		{
			name: "during up",
			configure: func(backend *fakeBackend, cancel context.CancelFunc) {
				backend.upErrors = map[string][]error{"first": {context.Canceled}}
				backend.afterUp = func(string) { cancel() }
			},
			wantCalls: []string{"discover", "open:first", "pull:first", "up:first"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			backend := &fakeBackend{projects: []ProjectRef{
				{Name: "first", Services: []string{"web"}},
				{Name: "second", Services: []string{"web"}},
			}}
			test.configure(backend, cancel)

			result, err := New(backend, nil).Run(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("Run() error = %v, want cancellation", err)
			}
			if !slices.Equal(backend.calls, test.wantCalls) {
				t.Fatalf("calls = %v, want %v", backend.calls, test.wantCalls)
			}
			if result.PruneAttempted {
				t.Fatal("canceled run should not prune")
			}
			if len(result.Projects) != 1 {
				t.Fatalf("project results = %d, want 1", len(result.Projects))
			}

			joined, ok := err.(interface{ Unwrap() []error })
			if !ok {
				t.Fatalf("Run() error type = %T, want joined error", err)
			}
			items := joined.Unwrap()
			if len(items) != 1 {
				t.Fatalf("joined errors = %v, want only the project error", items)
			}
			if items[0] != result.Projects[0].Err {
				t.Fatalf("joined error = %v, want project error %v", items[0], result.Projects[0].Err)
			}
		})
	}
}

func TestRunHandlesReporterFailuresAtOperationBoundaries(t *testing.T) {
	t.Parallel()

	reportErr := errors.New("report failed")
	tests := []struct {
		name               string
		failedEvents       []string
		projects           []ProjectRef
		wantCalls          []string
		wantProjects       int
		wantPruneAttempted bool
		wantPruned         bool
	}{
		{
			name:         "project start stops before mutation",
			failedEvents: []string{"start:first"},
			projects: []ProjectRef{
				{Name: "first", Services: []string{"web"}},
				{Name: "second", Services: []string{"worker"}},
			},
			wantCalls: []string{"discover"},
		},
		{
			name:         "project finish stops new work but preserves cleanup",
			failedEvents: []string{"finish:first:converged"},
			projects: []ProjectRef{
				{Name: "first", Services: []string{"web"}},
				{Name: "second", Services: []string{"worker"}},
			},
			wantCalls:          []string{"discover", "open:first", "pull:first", "up:first", "prune"},
			wantProjects:       1,
			wantPruneAttempted: true,
			wantPruned:         true,
		},
		{
			name:         "skipped project finish stops before later mutation",
			failedEvents: []string{"finish:first:skipped"},
			projects: []ProjectRef{
				{Name: "first"},
				{Name: "second", Services: []string{"worker"}},
			},
			wantCalls:    []string{"discover"},
			wantProjects: 1,
		},
		{
			name:         "failed discovery finish stops before later mutation",
			failedEvents: []string{"finish:first:failed"},
			projects: []ProjectRef{
				{Name: "first", Err: errors.New("bad labels")},
				{Name: "second", Services: []string{"worker"}},
			},
			wantCalls:    []string{"discover"},
			wantProjects: 1,
		},
		{
			name:               "prune start failure does not suppress cleanup",
			failedEvents:       []string{"prune:start"},
			projects:           []ProjectRef{{Name: "first", Services: []string{"web"}}},
			wantCalls:          []string{"discover", "open:first", "pull:first", "up:first", "prune"},
			wantProjects:       1,
			wantPruneAttempted: true,
			wantPruned:         true,
		},
		{
			name:               "prune finish reports after completed cleanup",
			failedEvents:       []string{"prune:finish:ok"},
			projects:           []ProjectRef{{Name: "first", Services: []string{"web"}}},
			wantCalls:          []string{"discover", "open:first", "pull:first", "up:first", "prune"},
			wantProjects:       1,
			wantPruneAttempted: true,
			wantPruned:         true,
		},
		{
			name: "persistent reporter failure does not suppress cleanup",
			failedEvents: []string{
				"start:second",
				"prune:start",
				"prune:finish:ok",
			},
			projects: []ProjectRef{
				{Name: "first", Services: []string{"web"}},
				{Name: "second", Services: []string{"worker"}},
			},
			wantCalls:          []string{"discover", "open:first", "pull:first", "up:first", "prune"},
			wantProjects:       1,
			wantPruneAttempted: true,
			wantPruned:         true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			backend := &fakeBackend{projects: test.projects}
			failures := make(map[string]error, len(test.failedEvents))
			for _, event := range test.failedEvents {
				failures[event] = reportErr
			}
			reporter := &recordingReporter{failures: failures}

			result, err := New(backend, reporter).Run(t.Context())
			if !errors.Is(err, reportErr) {
				t.Fatalf("Run() error = %v, want reporter error", err)
			}
			if !slices.Equal(backend.calls, test.wantCalls) {
				t.Fatalf("calls = %v, want %v", backend.calls, test.wantCalls)
			}
			if len(result.Projects) != test.wantProjects {
				t.Fatalf("project results = %d, want %d", len(result.Projects), test.wantProjects)
			}
			if result.PruneAttempted != test.wantPruneAttempted || result.Pruned != test.wantPruned {
				t.Fatalf(
					"prune result = attempted:%v pruned:%v, want attempted:%v pruned:%v",
					result.PruneAttempted,
					result.Pruned,
					test.wantPruneAttempted,
					test.wantPruned,
				)
			}
		})
	}
}

type fakeBackend struct {
	projects        []ProjectRef
	discoverErr     error
	openErrors      map[string]error
	pullErrors      map[string]error
	upErrors        map[string][]error
	pruneErr        error
	afterOpen       func(string)
	afterPull       func(string)
	afterUp         func(string)
	calls           []string
	lifecycleEvents *[]string
}

type recordingReporter struct {
	events          []string
	lifecycleEvents *[]string
	failures        map[string]error
}

func (r *recordingReporter) ProjectStarted(project ProjectRef) error {
	return r.record("start:" + project.Name)
}

func (r *recordingReporter) ProjectFinished(project ProjectResult) error {
	return r.record("finish:" + project.Name + ":" + string(project.Status))
}

func (r *recordingReporter) PruneStarted() error {
	return r.record("prune:start")
}

func (r *recordingReporter) PruneFinished(err error) error {
	status := "ok"
	if err != nil {
		status = "error"
	}
	return r.record("prune:finish:" + status)
}

func (r *recordingReporter) record(event string) error {
	r.events = append(r.events, event)
	if r.lifecycleEvents != nil {
		*r.lifecycleEvents = append(*r.lifecycleEvents, event)
	}
	return r.failures[event]
}

func (f *fakeBackend) DiscoverProjects(context.Context) ([]ProjectRef, error) {
	f.recordCall("discover")
	return f.projects, f.discoverErr
}

func (f *fakeBackend) OpenProject(_ context.Context, ref ProjectRef) (ProjectSession, error) {
	f.recordCall("open:" + ref.Name)
	if f.afterOpen != nil {
		f.afterOpen(ref.Name)
	}
	if err := f.openErrors[ref.Name]; err != nil {
		return nil, err
	}
	return fakeProjectSession{backend: f, project: ref.Name}, nil
}

type fakeProjectSession struct {
	backend *fakeBackend
	project string
}

func (s fakeProjectSession) Pull(context.Context) error {
	s.backend.recordCall("pull:" + s.project)
	if s.backend.afterPull != nil {
		s.backend.afterPull(s.project)
	}
	return s.backend.pullErrors[s.project]
}

func (s fakeProjectSession) Up(context.Context) error {
	s.backend.recordCall("up:" + s.project)
	var err error
	if sequence := s.backend.upErrors[s.project]; len(sequence) > 0 {
		err = sequence[0]
		s.backend.upErrors[s.project] = sequence[1:]
	}
	if s.backend.afterUp != nil {
		s.backend.afterUp(s.project)
	}
	return err
}

func (f *fakeBackend) PruneImages(context.Context) error {
	f.recordCall("prune")
	return f.pruneErr
}

func (f *fakeBackend) recordCall(call string) {
	f.calls = append(f.calls, call)
	if f.lifecycleEvents != nil && call != "discover" {
		*f.lifecycleEvents = append(*f.lifecycleEvents, call)
	}
}

func statuses(results []ProjectResult) []ProjectStatus {
	result := make([]ProjectStatus, len(results))
	for i := range results {
		result[i] = results[i].Status
	}
	return result
}

func countCalls(calls []string, target string) int {
	count := 0
	for _, call := range calls {
		if call == target {
			count++
		}
	}
	return count
}
