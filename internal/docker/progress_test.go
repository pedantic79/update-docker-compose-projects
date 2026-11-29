package docker

import (
	"bytes"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/docker/cli/cli/streams"
	"github.com/docker/compose/v5/pkg/api"
)

func TestProjectEventProcessorUsesPlainOutputWhenANSIIsUnavailable(t *testing.T) {
	tests := []struct {
		name     string
		terminal bool
		noColor  string
		term     string
	}{
		{name: "redirected output", term: "xterm-256color"},
		{name: "NO_COLOR", terminal: true, noColor: "1", term: "xterm-256color"},
		{name: "dumb terminal", terminal: true, term: "dumb"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", test.noColor)
			t.Setenv("TERM", test.term)

			var output bytes.Buffer
			out := streams.NewOut(&output)
			out.SetIsTerminal(test.terminal)
			projectEventProcessor(out, io.Discard).On(api.Resource{
				ID:     "Image app",
				Text:   "Pulled",
				Status: api.Done,
			})

			if bytes.Contains(output.Bytes(), []byte("\x1b")) {
				t.Fatalf("plain progress contains ANSI escapes: %q", output.String())
			}
		})
	}
}

func TestProjectEventProcessorRedrawsTerminalRowsWithoutLosingThem(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer
		out := streams.NewOut(&output)
		out.SetIsTerminal(true)
		progress := projectEventProcessor(out, io.Discard)

		// The image ID is wider than the container ID, so the image row is
		// unchanged when "up" redraws the block and Compose skips it.
		progress.Start(t.Context(), "pull")
		progress.On(api.Resource{ID: "Image ghcr.io/example/billing-api:latest", Text: "Pulled", Status: api.Done})
		progress.Done("pull", true)
		synctest.Wait()
		progress.Start(t.Context(), "up")
		progress.On(api.Resource{ID: "Container billing-web-1", Text: "Recreated", Status: api.Done})
		progress.Done("up", true)
		synctest.Wait()

		screen := renderTerminal(output.String())
		if !slices.ContainsFunc(screen, func(row string) bool {
			return strings.Contains(row, "Image ghcr.io/example/billing-api:latest")
		}) {
			t.Fatalf("unchanged pull row was erased; screen:\n%s", strings.Join(screen, "\n"))
		}
		if !slices.ContainsFunc(screen, func(row string) bool {
			return strings.Contains(row, "Container billing-web-1")
		}) {
			t.Fatalf("up row is missing; screen:\n%s", strings.Join(screen, "\n"))
		}
		header := screen[0]
		if !strings.Contains(header, "up") || strings.Contains(header, "pull") {
			t.Fatalf("header = %q, want the up header without stale pull text", header)
		}
	})
}

// renderTerminal replays the subset of ANSI output used by Compose's progress
// renderer and returns the visible rows with trailing spaces trimmed.
func renderTerminal(output string) []string {
	var rows [][]rune
	row, col := 0, 0
	ensureRow := func() {
		for len(rows) <= row {
			rows = append(rows, nil)
		}
	}
	input := []rune(output)
	for i := 0; i < len(input); i++ {
		switch r := input[i]; {
		case r == '\x1b' && i+1 < len(input) && input[i+1] == '[':
			j := i + 2
			for j < len(input) && (input[j] < '@' || input[j] > '~') {
				j++
			}
			if j == len(input) {
				return trimRows(rows)
			}
			n, err := strconv.Atoi(string(input[i+2 : j]))
			if err != nil {
				n = 0
			}
			switch input[j] {
			case 'A':
				row = max(row-max(n, 1), 0)
			case 'G':
				col = max(n-1, 0)
			case 'K':
				ensureRow()
				if n == 2 {
					rows[row] = nil
				} else if col < len(rows[row]) {
					rows[row] = rows[row][:col]
				}
			}
			i = j
		case r == '\n':
			row++
			col = 0
		case r == '\r':
			col = 0
		default:
			ensureRow()
			for len(rows[row]) <= col {
				rows[row] = append(rows[row], ' ')
			}
			rows[row][col] = r
			col++
		}
	}
	return trimRows(rows)
}

func trimRows(rows [][]rune) []string {
	result := make([]string, 0, len(rows))
	for _, row := range rows {
		result = append(result, strings.TrimRight(string(row), " "))
	}
	return result
}

func TestProjectEventProcessorKeepsTerminalProgressScopedToProject(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	synctest.Test(t, func(t *testing.T) {
		var output bytes.Buffer
		out := streams.NewOut(&output)
		out.SetIsTerminal(true)
		first := projectEventProcessor(out, io.Discard)
		first.Start(t.Context(), "pull")
		first.On(api.Resource{ID: "Image first", Text: "Pulled", Status: api.Done})
		first.Done("pull", true)
		// Wait for the renderer's goroutine before inspecting or resetting output.
		synctest.Wait()
		if !bytes.Contains(output.Bytes(), []byte("Image first")) {
			t.Fatalf("first project pull progress is missing: %q", output.String())
		}

		output.Reset()
		first.Start(t.Context(), "up")
		first.On(api.Resource{ID: "Container first-web", Text: "Recreated", Status: api.Done})
		first.Done("up", true)
		synctest.Wait()
		if !bytes.Contains(output.Bytes(), []byte("Image first")) ||
			!bytes.Contains(output.Bytes(), []byte("Container first-web")) {
			t.Fatalf("first project did not retain pull progress through up: %q", output.String())
		}

		output.Reset()
		second := projectEventProcessor(out, io.Discard)
		second.Start(t.Context(), "pull")
		second.On(api.Resource{ID: "Image second", Text: "Pulled", Status: api.Done})
		second.Done("pull", true)
		synctest.Wait()
		if !bytes.Contains(output.Bytes(), []byte("Image second")) || bytes.Contains(output.Bytes(), []byte("first")) {
			t.Fatalf("second project progress includes stale first project: %q", output.String())
		}
	})
}
