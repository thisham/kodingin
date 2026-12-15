package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/thisham/kodingin/internal/domain/agent"
)

type fakeDelegator struct {
	err     error
	got     []agent.Request
	reports []agent.Report
}

func (f *fakeDelegator) Delegate(_ context.Context, tasks []agent.Request) ([]agent.Report, error) {
	f.got = tasks
	if f.err != nil {
		return nil, f.err
	}
	return f.reports, nil
}

func TestDelegateTaskTool(t *testing.T) {
	cases := []struct {
		name    string
		args    string
		deleg   *fakeDelegator
		wantErr string
		want    []string
	}{
		{
			name: "runs tasks",
			args: `{"tasks":[{"label":"files","prompt":"list files"},{"prompt":"read go.mod"}]}`,
			deleg: &fakeDelegator{reports: []agent.Report{
				{Label: "files", Answer: "a.go", Steps: 2},
				{Label: "task 2", Error: "not found"},
			}},
			want: []string{"## files", "a.go", "steps: 2", "## task 2", "error: not found"},
		},
		{name: "no delegator", args: `{"tasks":[{"prompt":"go"}]}`, deleg: nil, wantErr: agent.ErrNoDelegator.Error()},
		{name: "bad json", args: `{`, deleg: &fakeDelegator{}, wantErr: "delegate_task"},
		{name: "delegator failure", args: `{"tasks":[{"prompt":"go"}]}`, deleg: &fakeDelegator{err: errors.New("too many tasks: 5")}, wantErr: "too many tasks: 5"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var tool DelegateTask
			if tt.deleg != nil {
				tool.Delegator = tt.deleg
			}
			got, err := tool.Run(context.Background(), []byte(tt.args))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q in %q", want, got)
				}
			}
		})
	}
}

func TestDelegateTaskLabelsAndSchema(t *testing.T) {
	d := &fakeDelegator{reports: []agent.Report{{Label: "task 1", Answer: "ok"}}}
	tool := DelegateTask{Delegator: d}
	if tool.Name() != "delegate_task" || tool.Dangerous() {
		t.Fatalf("unexpected tool identity: %s dangerous=%v", tool.Name(), tool.Dangerous())
	}
	if _, err := tool.Run(context.Background(), []byte(`{"tasks":[{"prompt":"go"}]}`)); err != nil {
		t.Fatal(err)
	}
	if len(d.got) != 1 || d.got[0].Label != "task 1" || d.got[0].Prompt != "go" {
		t.Fatalf("unexpected requests: %+v", d.got)
	}
	if !strings.Contains(string(tool.Schema()), `"maxItems":4`) {
		t.Fatalf("schema does not bound tasks: %s", tool.Schema())
	}
}
