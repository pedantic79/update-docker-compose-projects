package docker

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/docker/compose/v5/pkg/api"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/pedantic79/update-docker-compose-projects/internal/updater"
)

func TestProjectRefFromContainersPreservesMetadataAndTypedState(t *testing.T) {
	t.Parallel()

	web := composeContainer("web-1", "billing", "web", container.StateExited)
	web.Labels[api.ConfigFilesLabel] = "/srv/base.yml,/srv/prod.yml"
	web.Labels[api.EnvironmentFileLabel] = "/srv/common.env,/srv/prod.env"
	webRunningReplica := composeContainer("web-2", "billing", "web", container.StateRunning)
	webRunningReplica.Labels[api.ConfigFilesLabel] = web.Labels[api.ConfigFilesLabel]
	webRunningReplica.Labels[api.EnvironmentFileLabel] = web.Labels[api.EnvironmentFileLabel]
	secondWebRunningReplica := webRunningReplica
	secondWebRunningReplica.ID = "web-3"
	worker := composeContainer("worker-1", "billing", "worker", container.StatePaused)
	worker.Labels[api.ConfigFilesLabel] = web.Labels[api.ConfigFilesLabel]
	worker.Labels[api.EnvironmentFileLabel] = web.Labels[api.EnvironmentFileLabel]
	oneOff := api.ContainerSummary{
		ID:     "run-1",
		Labels: map[string]string{api.OneoffLabel: "True"},
		State:  container.StateRunning,
	}

	got := projectRefFromContainers("billing", []api.ContainerSummary{
		worker, oneOff, web, webRunningReplica, secondWebRunningReplica,
	})
	want := updater.ProjectRef{
		Name:        "billing",
		Status:      "exited(1), paused(1), running(2)",
		ConfigPaths: []string{"/srv/base.yml", "/srv/prod.yml"},
		WorkingDir:  "/srv/billing",
		EnvFiles:    []string{"/srv/common.env", "/srv/prod.env"},
		Services:    []string{"web"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("project ref = %#v, want %#v", got, want)
	}
}

func TestProjectRefFromContainersOnlyOneOffIsSkipped(t *testing.T) {
	t.Parallel()

	got := projectRefFromContainers("tools", []api.ContainerSummary{{
		ID:     "run-1",
		Labels: map[string]string{api.OneoffLabel: "true"},
		State:  container.StateRunning,
	}})
	if !reflect.DeepEqual(got, updater.ProjectRef{Name: "tools"}) {
		t.Fatalf("project ref = %#v", got)
	}
}

func TestProjectRefFromContainersSkipsJobRunAndRelayContainers(t *testing.T) {
	t.Parallel()

	web := composeContainer("web-1", "app", "web", container.StateRunning)
	web.Labels[api.EnvironmentFileLabel] = "/srv/app/prod.env"
	// Compose labels job runs and provider relays like services, but records
	// no environment files on them. The engine adds the job run label, and
	// Compose detects it by presence alone.
	jobRun := composeContainer("job-run-1", "app", "nightly-backup", container.StateRunning)
	jobRun.Labels[jobRunLabel] = "job-id"
	finishedJobRun := composeContainer("job-run-0", "app", "nightly-backup", container.StateExited)
	finishedJobRun.Labels[jobRunLabel] = ""
	relay := composeContainer("relay-1", "app", "model", container.StateRunning)
	relay.Labels[api.RelayLabel] = "routes-hash"

	got := projectRefFromContainers("app", []api.ContainerSummary{jobRun, finishedJobRun, relay, web})
	want := updater.ProjectRef{
		Name:        "app",
		Status:      "running(1)",
		ConfigPaths: []string{"/srv/app/compose.yml"},
		WorkingDir:  "/srv/app",
		EnvFiles:    []string{"/srv/app/prod.env"},
		Services:    []string{"web"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("project ref = %#v, want %#v", got, want)
	}
}

func TestProjectRefFromContainersUsesOnlyRunningContainerMetadata(t *testing.T) {
	t.Parallel()

	running := composeContainer("web-1", "app", "web", container.StateRunning)
	runningWorker := composeContainer("worker-2", "app", "worker", container.StateRunning)
	stopped := composeContainer("worker-1", "app", "worker", container.StateExited)
	stopped.Labels[api.ConfigFilesLabel] = "/stale/compose.yml"
	delete(stopped.Labels, api.WorkingDirLabel)
	delete(stopped.Labels, api.ServiceLabel)

	got := projectRefFromContainers("app", []api.ContainerSummary{stopped, running, runningWorker})
	want := updater.ProjectRef{
		Name:        "app",
		Status:      "exited(1), running(2)",
		ConfigPaths: []string{"/srv/app/compose.yml"},
		WorkingDir:  "/srv/app",
		Services:    []string{"web", "worker"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("project ref = %#v, want %#v", got, want)
	}
}

func TestProjectRefFromContainersSkipsStoppedProjectWithoutMetadata(t *testing.T) {
	t.Parallel()

	stopped := api.ContainerSummary{
		ID:     "old-worker",
		Labels: map[string]string{api.OneoffLabel: "False"},
		State:  container.StateExited,
	}

	got := projectRefFromContainers("app", []api.ContainerSummary{stopped})
	want := updater.ProjectRef{Name: "app", Status: "exited(1)"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("project ref = %#v, want %#v", got, want)
	}
}

func TestProjectRefFromContainersRejectsInvalidMetadata(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		containers func() []api.ContainerSummary
		wantError  string
		wantStatus string
	}{
		{
			name: "missing required label",
			containers: func() []api.ContainerSummary {
				value := composeContainer("web-1", "app", "web", container.StateRunning)
				delete(value.Labels, api.WorkingDirLabel)
				return []api.ContainerSummary{value}
			},
			wantError:  "missing label \"" + api.WorkingDirLabel + "\"",
			wantStatus: "running(1)",
		},
		{
			name: "wrong project",
			containers: func() []api.ContainerSummary {
				return []api.ContainerSummary{composeContainer("web-1", "other", "web", container.StateRunning)}
			},
			wantError:  "project label is \"other\", want \"app\"",
			wantStatus: "running(1)",
		},
		{
			name: "inconsistent config files",
			containers: func() []api.ContainerSummary {
				first := composeContainer("web-1", "app", "web", container.StateRunning)
				second := composeContainer("worker-1", "app", "worker", container.StateRunning)
				second.Labels[api.ConfigFilesLabel] = "/different.yml"
				return []api.ContainerSummary{first, second}
			},
			wantError:  "inconsistent label \"" + api.ConfigFilesLabel + "\"",
			wantStatus: "running(2)",
		},
		{
			name: "inconsistent environment files",
			containers: func() []api.ContainerSummary {
				first := composeContainer("web-1", "app", "web", container.StateRunning)
				second := composeContainer("worker-1", "app", "worker", container.StateRunning)
				second.Labels[api.EnvironmentFileLabel] = "/different.env"
				return []api.ContainerSummary{first, second}
			},
			wantError:  "inconsistent label \"" + api.EnvironmentFileLabel + "\"",
			wantStatus: "running(2)",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := projectRefFromContainers("app", test.containers())
			if got.Err == nil || !strings.Contains(got.Err.Error(), test.wantError) {
				t.Fatalf("Err = %v, want substring %q", got.Err, test.wantError)
			}
			// The project keeps its identity and display state, but no launch
			// metadata, so it cannot be updated from inconsistent labels.
			want := updater.ProjectRef{Name: "app", Status: test.wantStatus, Err: got.Err}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("project ref = %#v, want %#v", got, want)
			}
			if got.Eligible() {
				t.Fatal("project with invalid metadata should not be eligible")
			}
		})
	}
}

func TestDiscoverProjectsUsesTypedContainersAndSortsResults(t *testing.T) {
	t.Parallel()

	compose := &fakeCompose{
		stacks: []api.Stack{{Name: "zeta"}, {Name: "alpha"}},
		containers: map[string][]api.ContainerSummary{
			"zeta":  {composeContainer("zeta-web", "zeta", "web", container.StateExited)},
			"alpha": {composeContainer("alpha-web", "alpha", "web", container.StateRunning)},
		},
	}
	backend := &Backend{compose: compose, engine: &fakeEngine{}}

	got, err := backend.DiscoverProjects(t.Context())
	if err != nil {
		t.Fatalf("DiscoverProjects() error = %v", err)
	}
	if !compose.listOptions.All {
		t.Fatal("ListOptions.All = false, want true")
	}
	for name, options := range compose.psOptions {
		if !options.All {
			t.Errorf("PsOptions.All for %s = false, want true", name)
		}
	}
	if gotNames := []string{got[0].Name, got[1].Name}; !slices.Equal(gotNames, []string{"alpha", "zeta"}) {
		t.Fatalf("project order = %v", gotNames)
	}
	if !got[0].Eligible() || got[1].Eligible() {
		t.Fatalf("eligibility = alpha:%v zeta:%v", got[0].Eligible(), got[1].Eligible())
	}
}

func TestDiscoverProjectsListFailureIsFatal(t *testing.T) {
	t.Parallel()

	listErr := errors.New("list failed")
	backend := &Backend{compose: &fakeCompose{listErr: listErr}, engine: &fakeEngine{}}
	refs, err := backend.DiscoverProjects(t.Context())
	if !errors.Is(err, listErr) || !strings.Contains(err.Error(), "list projects") {
		t.Fatalf("list error = %v", err)
	}
	if refs != nil {
		t.Fatalf("refs = %#v, want nil", refs)
	}
}

func TestDiscoverProjectsIsolatesProjectFailures(t *testing.T) {
	t.Parallel()

	psErr := errors.New("ps failed")
	invalid := composeContainer("invalid-web", "invalid", "web", container.StateRunning)
	delete(invalid.Labels, api.ConfigFilesLabel)
	backend := &Backend{compose: &fakeCompose{
		stacks: []api.Stack{
			{Name: "valid"},
			{Name: "ps-fails", Status: "running(1)"},
			{Name: "invalid"},
		},
		containers: map[string][]api.ContainerSummary{
			"valid":   {composeContainer("valid-web", "valid", "web", container.StateRunning)},
			"invalid": {invalid},
		},
		psErrors: map[string]error{"ps-fails": psErr},
	}, engine: &fakeEngine{}}

	refs, err := backend.DiscoverProjects(t.Context())
	if err != nil {
		t.Fatalf("DiscoverProjects() error = %v, want per-project errors", err)
	}
	if len(refs) != 3 {
		t.Fatalf("refs = %#v, want one per project", refs)
	}
	if got := []string{refs[0].Name, refs[1].Name, refs[2].Name}; !slices.Equal(got, []string{"invalid", "ps-fails", "valid"}) {
		t.Fatalf("project order = %v", got)
	}

	if err := refs[0].Err; err == nil || !strings.Contains(err.Error(), "missing label") {
		t.Fatalf("invalid project Err = %v", err)
	}
	if refs[0].Status != "running(1)" || refs[0].Eligible() {
		t.Fatalf("invalid project = %#v", refs[0])
	}

	if err := refs[1].Err; !errors.Is(err, psErr) || !strings.Contains(err.Error(), "list containers") {
		t.Fatalf("ps-fails project Err = %v", err)
	}
	if refs[1].Status != "running(1)" || refs[1].Eligible() {
		t.Fatalf("ps-fails project = %#v", refs[1])
	}

	if refs[2].Err != nil || !refs[2].Eligible() {
		t.Fatalf("valid project = %#v", refs[2])
	}
}

func TestDiscoverProjectsStopsWhenContainerListingObservesCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	compose := &fakeCompose{
		stacks:   []api.Stack{{Name: "first"}, {Name: "second"}},
		psErrors: map[string]error{"first": errors.New("request aborted")},
		afterPs:  func(string) { cancel() },
	}
	backend := &Backend{compose: compose, engine: &fakeEngine{}}

	refs, err := backend.DiscoverProjects(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DiscoverProjects() error = %v, want canceled", err)
	}
	if refs != nil {
		t.Fatalf("refs = %#v, want nil", refs)
	}
	if _, ok := compose.psOptions["second"]; ok {
		t.Fatal("Ps called for second project after cancellation")
	}
}

func TestDiscoverProjectsHonorsCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	compose := &fakeCompose{stacks: []api.Stack{{Name: "app"}}}
	backend := &Backend{compose: compose, engine: &fakeEngine{}}

	_, err := backend.DiscoverProjects(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DiscoverProjects() error = %v, want canceled", err)
	}
	if len(compose.psOptions) != 0 {
		t.Fatalf("Ps calls = %v, want none", compose.psOptions)
	}
}

func TestSplitLabelListPreservesPathsAndOrder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value string
		want  []string
	}{
		{name: "missing label"},
		{name: "empty entries", value: ",,", want: []string{}},
		{
			name:  "ordered paths with empty entries",
			value: ",/srv/prod.yml,,/srv/base.yml,",
			want:  []string{"/srv/prod.yml", "/srv/base.yml"},
		},
		{
			name:  "whitespace and duplicates are preserved",
			value: " /srv/my app.env ,/srv/prod.env, /srv/my app.env ",
			want:  []string{" /srv/my app.env ", "/srv/prod.env", " /srv/my app.env "},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got := splitLabelList(test.value)
			if !slices.Equal(got, test.want) || (got == nil) != (test.want == nil) {
				t.Fatalf("splitLabelList(%q) = %#v, want %#v", test.value, got, test.want)
			}
		})
	}
}

func composeContainer(id, project, service string, state container.ContainerState) api.ContainerSummary {
	return api.ContainerSummary{
		ID:    id,
		State: state,
		Labels: map[string]string{
			api.ProjectLabel:     project,
			api.ConfigFilesLabel: "/srv/" + project + "/compose.yml",
			api.WorkingDirLabel:  "/srv/" + project,
			api.ServiceLabel:     service,
			api.OneoffLabel:      "False",
		},
	}
}

type fakeCompose struct {
	stacks      []api.Stack
	listErr     error
	listOptions api.ListOptions
	containers  map[string][]api.ContainerSummary
	psErrors    map[string]error
	psOptions   map[string]api.PsOptions
	afterPs     func(string)
	loadResult  *types.Project
	loadErr     error
	loadOptions api.ProjectLoadOptions
	pullErr     error
	pullProject *types.Project
	pullOptions api.PullOptions
	upErr       error
	upProject   *types.Project
	upOptions   api.UpOptions
}

func (f *fakeCompose) List(_ context.Context, options api.ListOptions) ([]api.Stack, error) {
	f.listOptions = options
	return f.stacks, f.listErr
}

func (f *fakeCompose) Ps(_ context.Context, project string, options api.PsOptions) ([]api.ContainerSummary, error) {
	if f.psOptions == nil {
		f.psOptions = map[string]api.PsOptions{}
	}
	f.psOptions[project] = options
	if f.afterPs != nil {
		f.afterPs(project)
	}
	return f.containers[project], f.psErrors[project]
}

func (f *fakeCompose) LoadProject(_ context.Context, options api.ProjectLoadOptions) (*types.Project, error) {
	f.loadOptions = options
	return f.loadResult, f.loadErr
}

func (f *fakeCompose) Pull(_ context.Context, project *types.Project, options api.PullOptions) error {
	f.pullProject = project
	f.pullOptions = options
	return f.pullErr
}

func (f *fakeCompose) Up(_ context.Context, project *types.Project, options api.UpOptions) error {
	f.upProject = project
	f.upOptions = options
	return f.upErr
}

type fakeEngine struct {
	pruneErr     error
	pruneOptions client.ImagePruneOptions
	pruneCalls   int
	closeErr     error
	closeCalls   int
}

func (f *fakeEngine) ImagePrune(_ context.Context, options client.ImagePruneOptions) (client.ImagePruneResult, error) {
	f.pruneCalls++
	f.pruneOptions = options
	return client.ImagePruneResult{}, f.pruneErr
}

func (f *fakeEngine) Close() error {
	f.closeCalls++
	return f.closeErr
}
