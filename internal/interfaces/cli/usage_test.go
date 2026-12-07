package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/thisham/kodingin/internal/domain/credit"
	"github.com/thisham/kodingin/internal/domain/llm"
)

type fakeCredit struct {
	rep credit.Report
	err error
	key string
}

func (f *fakeCredit) Credit(context.Context) (credit.Report, error) { return f.rep, f.err }
func (f *fakeCredit) SetKey(k string)                               { f.key = k }
func (f *fakeCredit) HasKey() bool                                  { return f.key != "" }

func TestUsageCreditCommand(t *testing.T) {
	report := credit.Report{
		Currency:    "IDR",
		Balance:     &credit.Balance{Balance: 85000, Held: 1200, FreeCredit: 10000, Available: 93800, Wallet: 482500},
		MonthCharge: 15230.5, MonthSaved: 120,
		MonthModels: []credit.ModelSpend{{Model: "hy4", Requests: 412, Input: 1_210_000, Cached: 380_000, Output: 214_000, Charge: 15230.5}},
		Period:      &credit.Period{Days: 30, Requests: 500, Errors: 5, Input: 1_500_000, Output: 250_000, Charge: 18000},
	}
	for _, tt := range []struct {
		name, arg, key, input string
		err                   error
		want, notWant         []string
		savedKey              string
	}{
		{name: "report", key: "hel_1", want: []string{"Rp 93.800", "wallet Rp 482.500", "Rp 15.231", "saved Rp 120", "hy4", "412", "Last 30 days", "500 requests (5 errors)"}},
		{name: "project key", key: "hel_1", want: []string{"not shown: whole-account", "Rp 15.231"}},
		{name: "rejected", key: "hel_1", err: credit.ErrNoKey, want: []string{"revoked"}, notWant: []string{"Available"}},
		{name: "login prompt", input: "hel_abc\n", want: []string{"Available", "saved to"}, savedKey: "hel_abc"},
		{name: "rejected key", input: "hel_old\n", err: credit.ErrNoKey, want: []string{"rejected"}, notWant: []string{"Available"}},
		{name: "gateway key", input: "hel_ai_abc\n", want: []string{"AI Gateway key"}, notWant: []string{"Available"}},
		{name: "bad key", input: "garbage\n", want: []string{"nothing saved"}, notWant: []string{"Available"}},
		{name: "inline rejected", key: "hel_1", arg: "hel_leak", want: []string{"hidden prompt"}, notWant: []string{"Available"}},
		{name: "logout", key: "hel_1", arg: "logout", want: []string{"removed"}, savedKey: "-"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			fc := &fakeCredit{rep: report, err: tt.err, key: tt.key}
			if tt.name == "project key" {
				fc.rep.Balance, fc.rep.BalanceNote = nil, "whole-account key needed"
			}
			saved := map[string]string{}
			r := &REPL{out: &out, credit: fc,
				prompt: func(string, bool) (string, error) { return tt.input, nil },
				saveSettings: func(m map[string]string) (string, error) {
					for k, v := range m {
						saved[k] = v
					}
					return "/tmp/env", nil
				}}
			r.usageCreditCmd(context.Background(), tt.arg)
			got := out.String()
			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in:\n%s", w, got)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(got, w) {
					t.Errorf("unexpected %q in:\n%s", w, got)
				}
			}
			switch tt.savedKey {
			case "":
				if _, ok := saved[managementKeyName]; ok {
					t.Errorf("key saved unexpectedly")
				}
				if tt.input != "" && fc.HasKey() {
					t.Errorf("rejected key kept in session: %q", fc.key)
				}
			case "-":
				if v, ok := saved[managementKeyName]; !ok || v != "" || fc.HasKey() {
					t.Errorf("logout did not clear key")
				}
			default:
				if saved[managementKeyName] != tt.savedKey || fc.key != tt.savedKey {
					t.Errorf("saved %q, client %q", saved[managementKeyName], fc.key)
				}
			}
		})
	}
}

func TestMoney(t *testing.T) {
	for v, want := range map[float64]string{0: "Rp 0", 0.547: "Rp 0,55", 54.7: "Rp 55", 15230.5: "Rp 15.231", 1234567: "Rp 1.234.567", -2500: "-Rp 2.500"} {
		if got := money("IDR", v); got != want {
			t.Errorf("money(%v) = %q, want %q", v, got, want)
		}
	}
	if got := money("USD", 1.5); got != "USD 1.50" {
		t.Errorf("money(USD) = %q", got)
	}
}

func TestUsageCommandSession(t *testing.T) {
	var out bytes.Buffer
	r := &REPL{out: &out, model: "fallback"}
	r.OnUsage(llm.Usage{Model: "m1", PromptTokens: 12000, CachedTokens: 9000, CompletionTokens: 40})
	r.OnUsage(llm.Usage{PromptTokens: 10, CompletionTokens: 1})
	r.usageCmd(context.Background())
	got := out.String()
	for _, w := range []string{"m1", "12.0K", "9000", "fallback", "total", "History"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}
