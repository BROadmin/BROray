package keenetic

import (
	"context"
	"fmt"
	"io"
	"os/exec"
)

// RecentSystemLog reads the native router log with a fixed command and bounded output.
func (n *NDMC) RecentSystemLog(ctx context.Context) ([]byte, error) {
	const limit = 96 << 10
	ctx, cancel := context.WithTimeout(ctx, n.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, n.Binary, "-c", "show log 220 once")
	cmd.Env = cleanEnv()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	if readErr != nil || len(data) > limit {
		cancel()
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if len(data) > limit {
		return nil, fmt.Errorf("%w: router log output too large", ErrTransport)
	}
	return data, waitErr
}
