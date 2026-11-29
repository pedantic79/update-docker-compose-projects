package docker

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/docker/compose/v5/pkg/api"
	"github.com/moby/moby/api/types/container"
	"github.com/pedantic79/update-docker-compose-projects/internal/updater"
)

func (b *Backend) DiscoverProjects(ctx context.Context) ([]updater.ProjectRef, error) {
	stacks, err := b.compose.List(ctx, api.ListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}

	refs := make([]updater.ProjectRef, 0, len(stacks))
	for _, stack := range stacks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		containers, err := b.compose.Ps(ctx, stack.Name, api.PsOptions{All: true})
		if err != nil {
			// Cancellation ends discovery. Any other failure belongs to this
			// project alone, so the remaining projects can still be updated.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			refs = append(refs, updater.ProjectRef{
				Name:   stack.Name,
				Status: stack.Status,
				Err:    fmt.Errorf("list containers: %w", err),
			})
			continue
		}

		refs = append(refs, projectRefFromContainers(stack.Name, containers))
	}

	slices.SortFunc(refs, func(a, b updater.ProjectRef) int {
		return strings.Compare(a.Name, b.Name)
	})
	return refs, nil
}

// jobRunLabel is the Docker Engine's reserved label on containers started by
// a Compose job run. Compose labels these containers like services, using the
// job name as the service, but excludes them from convergence. They are not
// services and must not be selected for update.
const jobRunLabel = "com.docker.job.id"

// isServiceContainer reports whether a container belongs to a long-running
// Compose service, rather than to `compose run`, a job run, or the network
// relay Compose deploys for a provider-managed service. A relay is not the
// service's workload, and it does not record the project's environment files.
func isServiceContainer(summary api.ContainerSummary) bool {
	if strings.EqualFold(summary.Labels[api.OneoffLabel], "true") {
		return false
	}
	if _, isJobRun := summary.Labels[jobRunLabel]; isJobRun {
		return false
	}
	_, isRelay := summary.Labels[api.RelayLabel]
	return !isRelay
}

// projectRefFromContainers describes one project from its containers. Invalid
// launch metadata is recorded in the returned ref's Err, so one misconfigured
// project does not prevent the others from being updated.
func projectRefFromContainers(projectName string, containers []api.ContainerSummary) updater.ProjectRef {
	ref := updater.ProjectRef{Name: projectName}
	states := map[string]int{}
	var running []api.ContainerSummary

	for _, summary := range containers {
		if !isServiceContainer(summary) {
			continue
		}
		states[string(summary.State)]++
		if summary.State == container.StateRunning {
			running = append(running, summary)
		}
	}

	ref.Status = formatStateCounts(states)
	if err := applyLaunchMetadata(&ref, running); err != nil {
		ref.Err = err
	}
	return ref
}

// applyLaunchMetadata records the launch metadata shared by a project's
// running containers. Projects without running containers need none because
// the updater reports them as skipped. On error, ref is left unchanged.
func applyLaunchMetadata(ref *updater.ProjectRef, running []api.ContainerSummary) error {
	if len(running) == 0 {
		return nil
	}

	var baseline containerMetadata
	services := map[string]struct{}{}
	for i, summary := range running {
		current, err := metadataFromContainer(ref.Name, summary)
		if err != nil {
			return err
		}
		if i == 0 {
			baseline = current
		} else if err := baseline.matchesProjectConfig(summary.ID, current); err != nil {
			return err
		}
		services[current.service] = struct{}{}
	}

	ref.ConfigPaths = splitLabelList(baseline.configFiles)
	ref.WorkingDir = baseline.workingDir
	ref.EnvFiles = splitLabelList(baseline.envFiles)
	ref.Services = slices.Sorted(maps.Keys(services))
	return nil
}

func formatStateCounts(states map[string]int) string {
	names := slices.Sorted(maps.Keys(states))

	parts := make([]string, 0, len(names))
	for _, state := range names {
		parts = append(parts, fmt.Sprintf("%s(%d)", state, states[state]))
	}
	return strings.Join(parts, ", ")
}

type containerMetadata struct {
	configFiles string
	workingDir  string
	envFiles    string
	service     string
}

func metadataFromContainer(projectName string, summary api.ContainerSummary) (containerMetadata, error) {
	required := []string{
		api.ProjectLabel,
		api.ConfigFilesLabel,
		api.WorkingDirLabel,
		api.ServiceLabel,
	}
	for _, label := range required {
		if summary.Labels[label] == "" {
			return containerMetadata{}, fmt.Errorf(
				"container %q: missing label %q",
				summary.ID,
				label,
			)
		}
	}

	if actual := summary.Labels[api.ProjectLabel]; actual != projectName {
		return containerMetadata{}, fmt.Errorf(
			"container %q: project label is %q, want %q",
			summary.ID,
			actual,
			projectName,
		)
	}

	return containerMetadata{
		configFiles: summary.Labels[api.ConfigFilesLabel],
		workingDir:  summary.Labels[api.WorkingDirLabel],
		envFiles:    summary.Labels[api.EnvironmentFileLabel],
		service:     summary.Labels[api.ServiceLabel],
	}, nil
}

func (m containerMetadata) matchesProjectConfig(containerID string, other containerMetadata) error {
	checks := []struct {
		label string
		left  string
		right string
	}{
		{api.ConfigFilesLabel, m.configFiles, other.configFiles},
		{api.WorkingDirLabel, m.workingDir, other.workingDir},
		{api.EnvironmentFileLabel, m.envFiles, other.envFiles},
	}
	for _, check := range checks {
		if check.left != check.right {
			return fmt.Errorf(
				"container %q: inconsistent label %q",
				containerID,
				check.label,
			)
		}
	}
	return nil
}

func splitLabelList(value string) []string {
	if value == "" {
		return nil
	}

	result := make([]string, 0, strings.Count(value, ",")+1)
	for part := range strings.SplitSeq(value, ",") {
		if part != "" {
			result = append(result, part)
		}
	}
	return result
}
