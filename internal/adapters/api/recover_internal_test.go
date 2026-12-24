package api

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"connectrpc.com/connect"
)

// TestRecoverHandlerLogsNoPanicValue: the value of a panic may quote a
// secret (a regular expression built from one did).
func TestRecoverHandlerLogsNoPanicValue(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		panic func()
		want  string
	}{
		{"a string", func() { panic("compile hunter2-secret") }, "a value of type string"},
		{"the runtime's", func() { _ = make([]int, 1)[len(t.Name())] }, "index out of range"},
	} {
		var logs bytes.Buffer
		h := recoverHandler(slog.New(slog.NewTextHandler(&logs, nil)))
		func() {
			defer func() {
				if err := h(context.Background(), connect.Spec{Procedure: "/x/Y"}, nil, recover()); connect.CodeOf(err) != connect.CodeInternal {
					t.Errorf("%s: %v", tt.name, err)
				}
			}()
			tt.panic()
		}()
		if out := logs.String(); !strings.Contains(out, tt.want) || !strings.Contains(out, "/x/Y") || strings.Contains(out, "hunter2") {
			t.Errorf("%s: logged %s", tt.name, out)
		}
	}
}
