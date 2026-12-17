package sessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.opentelemetry.io/collector/consumer"
	"go.uber.org/zap"

	"github.com/crucibledx/ember/internal/emit"
	"github.com/crucibledx/ember/internal/extension/registry"
	"github.com/crucibledx/ember/internal/problems"
)

// problemReadLimit bounds one read of the reports file, so a large backlog is sent over several polls.
const problemReadLimit = 1 << 20

// problemState is state/problems.json: how far the reports file has been sent. Head identifies the file by its
// first line, so a replaced file is read from the start. MidLine says the offset is inside an overlong line, whose
// rest is skipped up to its newline.
type problemState struct {
	Version int    `json:"version"`
	File    string `json:"file"`
	Offset  int64  `json:"offset"`
	Head    string `json:"head"`
	MidLine bool   `json:"mid_line,omitempty"`
}

// problemTail sends each new line of the workstream problem reports file as a log record.
type problemTail struct {
	path, home string
	lookback   time.Duration
	logs       consumer.Logs
	registry   *registry.Registry
	harnesses  []string
	resource   emit.Resource
	now        func() time.Time
	log        *zap.Logger
	state      *problemState
	// unsaved is set while state holds an accepted chunk that state/problems.json does not, so the write is retried
	// on the next poll even when nothing new arrives.
	unsaved bool
}

// homeRelative returns the rest of a path that starts with ~ and a separator.
func homeRelative(path string) (string, bool) {
	for _, prefix := range []string{"~/", `~\`} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			return rest, true
		}
	}
	return "", false
}

// problemsPath expands a leading ~ to the user's home.
func problemsPath(path, userHome string) string {
	if rest, ok := homeRelative(path); ok {
		return filepath.Join(userHome, rest)
	}
	return path
}

func (t *problemTail) Poll(ctx context.Context) error {
	if t.state == nil {
		state, err := loadProblemState(t.home)
		if err != nil {
			return err
		}
		if state.File != t.path {
			state = problemState{Version: 1, File: t.path}
		}
		t.state = &state
	}
	if t.unsaved {
		if err := t.save(); err != nil {
			return err
		}
	}
	file, err := os.Open(t.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open problem reports: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("read problem reports: %w", err)
	}
	head, err := firstLine(file)
	if err != nil {
		return fmt.Errorf("read problem reports: %w", err)
	}
	// Without its first line the file cannot be told from a replacement; a line finished after the hash was taken
	// would otherwise be saved under an empty head and sent again on the next poll.
	if head == "" {
		return nil
	}
	if info.Size() < t.state.Offset || t.state.Offset > 0 && head != t.state.Head {
		t.log.Info("problem reports file was replaced, reading it from the start")
		t.state.Offset, t.state.MidLine = 0, false
	}
	for ctx.Err() == nil && t.state.Offset < info.Size() {
		read, err := t.send(ctx, file, head)
		if err != nil || read == 0 {
			return err
		}
	}
	return ctx.Err()
}

// send reads and sends one chunk from the saved offset and returns how many bytes it read. The offset moves only
// once the records are accepted, so a failed export is retried on the next poll and a restart resends nothing.
func (t *problemTail) send(ctx context.Context, file *os.File, head string) (int64, error) {
	chunk := io.NewSectionReader(file, t.state.Offset, problemReadLimit)
	since := t.now().Add(-t.lookback)
	batch, err := problems.Scan(chunk, problemReadLimit, since, t.state.MidLine)
	if err != nil {
		return 0, fmt.Errorf("read problem reports: %w", err)
	}
	if batch.Consumed == 0 {
		return 0, nil
	}
	if batch.Invalid > 0 || batch.Redactions > 0 {
		t.log.Warn("problem reports skipped or redacted", zap.Int("invalid_lines", batch.Invalid),
			zap.Int("redactions", batch.Redactions))
	}
	if len(batch.Reports) > 0 {
		out := problems.Logs(batch.Reports, t.resource, t.run, t.now())
		if err := t.logs.ConsumeLogs(ctx, out); err != nil {
			return 0, fmt.Errorf("send problem reports: %w", err)
		}
	}
	t.state.Offset += batch.Consumed
	t.state.Head, t.state.MidLine, t.unsaved = head, batch.MidLine, true
	if err := t.save(); err != nil {
		return 0, err
	}
	return batch.Consumed, nil
}

func (t *problemTail) save() error {
	if err := saveProblemState(t.home, *t.state); err != nil {
		return err
	}
	t.unsaved = false
	return nil
}

// run finds the agent's run under any harness, so the report carries that run's workstream and work ids.
func (t *problemTail) run(sessionID string) (problems.Run, bool) {
	if t.registry == nil {
		return problems.Run{}, false
	}
	for _, name := range t.harnesses {
		if s, ok := t.registry.Get(registry.Key{Harness: name, RunID: sessionID}); ok {
			return problems.Run{Harness: name, WorkstreamID: s.WorkstreamID, WorkID: s.WorkID}, true
		}
	}
	return problems.Run{}, false
}

// firstLine hashes the file's first complete line, or its first 4 KiB. It is empty while that line is unfinished.
func firstLine(file *os.File) (string, error) {
	buf := make([]byte, 4096)
	n, err := file.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line := buf[:n]
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i+1]
	} else if n < len(buf) {
		return "", nil
	}
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:]), nil
}

func loadProblemState(home string) (problemState, error) {
	body, err := os.ReadFile(filepath.Join(home, "state", "problems.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return problemState{Version: 1}, nil
	}
	if err != nil {
		return problemState{}, fmt.Errorf("read problem report state: %w", err)
	}
	var state problemState
	if err := json.Unmarshal(body, &state); err != nil || state.Version != 1 || state.Offset < 0 {
		return problemState{}, errors.New("decode problem report state: unsupported schema; delete state/problems.json to resend the reports file")
	}
	return state, nil
}

func saveProblemState(home string, state problemState) error {
	body, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode problem report state: %w", err)
	}
	return writeState(home, "problems.json", body)
}
