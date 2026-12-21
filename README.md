# Update Docker Compose Projects

Updates the currently running services in Docker Compose projects:

1. Discovers projects and their running services from typed container state.
2. Reloads each project with its original name, Compose files, working
   directory, and environment files.
3. Pulls images for the running services.
4. Runs Compose convergence so only services whose image or configuration
   diverged are recreated.
5. Prunes dangling images once after at least one pull attempt.

Failures are isolated by project. A project whose containers cannot be listed
or carry inconsistent Compose metadata is reported as failed and left
untouched; only a failure to list the projects themselves stops the run. The
updater attempts the remaining projects, performs final cleanup when
appropriate, and exits nonzero with all errors. Containers started by
`compose run`, Compose job runs, and provider relay containers are not running
services and are never selected. Compose jobs are left untouched: updating a
project does not register, change, or run its jobs.
Each project is printed before its work begins, and its pull and convergence
progress share one project-scoped Compose renderer before the next project
starts with a fresh renderer.
Project names and statuses are colored when output is connected to a terminal;
redirected output and environments using `NO_COLOR` remain plain text.
This output contract and its rationale are recorded in
[ADR 0001](docs/adr/adr-0001-project-scoped-progress-output.md).

## Usage

```sh
update-docker-compose-projects                # update all projects now
update-docker-compose-projects --dry-run      # list what would be updated
update-docker-compose-projects --help         # short summary (also -h)
update-docker-compose-projects --agent-help   # full guide for AI agents and scripts
```

`--dry-run` lists the projects and running services in scope. It does not
contact registries, so it cannot tell which services have a newer image.

The help texts are in [help.txt](help.txt) and
[agent-help.txt](agent-help.txt). Update them when behavior changes. Any other
argument or combination exits with code 2 before Docker is contacted.

## Tests

The default test suite uses in-memory backends and does not require the Docker
binary or a running Docker daemon:

```sh
just test
```

Generate a coverage profile and print per-function coverage with:

```sh
just coverage
```

The unit tests cover the update workflow, failure aggregation, retries,
cancellation, cleanup policy, Compose project metadata validation, typed
running-service selection, and Docker adapter option construction.

## Development checks

Use Go 1.27.2 or newer and golangci-lint 2.14.0 or newer. Older linter
versions cannot read the Go 1.27.2 compiler's export data.

Format Go code with:

```sh
just fmt
```

Run formatting enforcement, `golangci-lint`, and the race-enabled test suite
with:

```sh
just check
```
