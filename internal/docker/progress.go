package docker

import (
	"io"
	"os"

	"github.com/docker/compose/v5/cmd/display"
	"github.com/docker/compose/v5/pkg/api"
)

type terminalWriter interface {
	io.Writer
	IsTerminal() bool
}

// projectEventProcessor returns a progress renderer for one project. The
// terminal renderer erases each row it redraws, so a shorter "up" header
// cannot leave a stale suffix from the preceding "pull" header.
func projectEventProcessor(out terminalWriter, info io.Writer) api.EventProcessor {
	if !out.IsTerminal() || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return display.Plain(out)
	}
	return display.Full(out, info, false)
}
