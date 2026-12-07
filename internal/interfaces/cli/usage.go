package cli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/thisham/kodingin/internal/domain/credit"
	"github.com/thisham/kodingin/internal/domain/llm"
	"github.com/thisham/kodingin/internal/domain/usage"
)

const managementKeyName = "KODINGIN_HELIPOD_API_KEY"

// CreditSource reads the account report and lets the session swap its key.
type CreditSource interface {
	credit.Reader
	SetKey(key string)
	HasKey() bool
}

// SetUsageStore injects persistence for /usage history. historyPath is shown to the user.
func (r *REPL) SetUsageStore(repo usage.Repository, historyPath string) {
	r.usageRepo, r.usagePath = repo, historyPath
}

// SetCreditSource injects the Helipod Management API client used by /usage-credit.
func (r *REPL) SetCreditSource(c CreditSource) { r.credit = c }

func (r *REPL) recordUsage(u llm.Usage) {
	rec := usage.Record{Time: time.Now(), Model: u.Model, Prompt: u.PromptTokens, Cached: u.CachedTokens, Completion: u.CompletionTokens}
	if rec.Model == "" {
		rec.Model = r.model
	}
	const maxSessionUsage = 1000
	if len(r.sessionUsage) >= maxSessionUsage {
		copy(r.sessionUsage, r.sessionUsage[len(r.sessionUsage)-maxSessionUsage+1:])
		r.sessionUsage = r.sessionUsage[:maxSessionUsage-1]
	}
	r.sessionUsage = append(r.sessionUsage, rec)
	if r.usageRepo == nil {
		return
	}
	if err := r.usageRepo.Append(context.Background(), rec); err != nil && !r.usageWarned {
		r.usageWarned = true
		fmt.Fprintf(r.out, "%snote: usage history not saved: %v%s\n", yellow, err, reset)
	}
}

// usageCmd prints this session per model, then saved history for today, 7 and 30 days.
func (r *REPL) usageCmd(ctx context.Context) {
	s := usage.Summarize(r.sessionUsage)
	fmt.Fprintf(r.out, "\n%sThis session%s\n", bold, reset)
	if s.Total.Calls == 0 {
		fmt.Fprintf(r.out, "  %sno model calls yet%s\n", dim, reset)
	} else {
		rows := [][]string{{"MODEL", "CALLS", "INPUT", "CACHED", "OUTPUT"}}
		for _, m := range s.ByModel {
			rows = append(rows, []string{m.Model, fmt.Sprint(m.Calls), compact(m.Prompt), compact(m.Cached), compact(m.Completion)})
		}
		if len(s.ByModel) > 1 {
			rows = append(rows, []string{"total", fmt.Sprint(s.Total.Calls), compact(s.Total.Prompt), compact(s.Total.Cached), compact(s.Total.Completion)})
		}
		r.table(rows, false)
	}

	fmt.Fprintf(r.out, "\n%sHistory%s %s%s%s\n", bold, reset, dim, r.usagePath, reset)
	if r.usageRepo == nil {
		fmt.Fprintf(r.out, "  %snot available%s\n\n", dim, reset)
		return
	}
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	recs, err := r.usageRepo.Since(ctx, midnight.AddDate(0, 0, -29))
	if err != nil {
		fmt.Fprintf(r.out, "  %s✗ %v%s\n\n", red, err, reset)
		return
	}
	if len(recs) == 0 {
		fmt.Fprintf(r.out, "  %sno saved history yet%s\n\n", dim, reset)
		return
	}
	rows := [][]string{{"PERIOD", "CALLS", "INPUT", "CACHED", "OUTPUT", "TOP MODEL"}}
	for _, p := range []struct {
		label string
		from  time.Time
	}{{"today", midnight}, {"7 days", midnight.AddDate(0, 0, -6)}, {"30 days", midnight.AddDate(0, 0, -29)}} {
		ps := usage.Summarize(usage.Since(recs, p.from))
		top := "-"
		if len(ps.ByModel) > 0 {
			top = ps.ByModel[0].Model
		}
		rows = append(rows, []string{p.label, fmt.Sprint(ps.Total.Calls), compact(ps.Total.Prompt), compact(ps.Total.Cached), compact(ps.Total.Completion), top})
	}
	r.table(rows, true)
	fmt.Fprintf(r.out, "  %sCounted by kodingin on this machine. Use /usage-credit for the account balance.%s\n\n", dim, reset)
}

// usageCreditCmd: "/usage-credit" shows the Helipod AI balance and spend,
// "login" saves a Helipod API key, "logout" clears it.
func (r *REPL) usageCreditCmd(ctx context.Context, arg string) {
	if r.credit == nil {
		fmt.Fprintf(r.out, "%scredit lookup is not available%s\n", red, reset)
		return
	}
	// pending is a newly pasted key; it is saved only after Helipod accepts it.
	var pending string
	switch {
	case arg == "logout":
		r.credit.SetKey("")
		if r.saveSettings != nil {
			if _, err := r.saveSettings(map[string]string{managementKeyName: ""}); err != nil {
				fmt.Fprintf(r.out, "%s✗ %v%s\n", red, err, reset)
				return
			}
		}
		fmt.Fprintf(r.out, "%s✓ Helipod API key removed%s\n", green, reset)
		return
	case arg == "login":
		pending = r.managementLogin()
		if pending == "" {
			return
		}
	case arg != "":
		fmt.Fprintf(r.out, "%susage: /usage-credit [login|logout]. Paste the key at the hidden prompt, not on the command line.%s\n", yellow, reset)
		return
	case !r.credit.HasKey():
		fmt.Fprintf(r.out, "  Helipod shows the AI balance through its Management API, which needs a Helipod API key (hel_...), not the AI key.\n")
		pending = r.managementLogin()
		if pending == "" {
			return
		}
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rep, err := r.credit.Credit(ctx)
	if errors.Is(err, credit.ErrNoKey) {
		if pending != "" {
			r.credit.SetKey("")
			fmt.Fprintf(r.out, "  %s✗ Helipod rejected that key, nothing saved.%s\n", red, reset)
			return
		}
		fmt.Fprintf(r.out, "  %s✗ Helipod API key missing, revoked or expired. Run /usage-credit login with a valid key.%s\n", red, reset)
		return
	}
	if err != nil {
		if pending != "" {
			r.credit.SetKey("")
			err = fmt.Errorf("%w (nothing saved)", err)
		}
		fmt.Fprintf(r.out, "  %s✗ %v%s\n", red, err, reset)
		return
	}
	if pending != "" {
		r.saveManagementKey(pending)
	}
	r.printCredit(rep)
}

// managementLogin asks for a Helipod API key and applies it to this session only. It returns "" when nothing usable was pasted.
func (r *REPL) managementLogin() string {
	fmt.Fprintf(r.out, "  %sCreate one at https://helipod.io/project → Settings → API keys: whole account, with the AI API product ticked.%s\n", dim, reset)
	v, err := r.askInput("  paste Helipod API key (hidden): ", true)
	if err != nil {
		return ""
	}
	key := strings.TrimSpace(v)
	switch {
	case strings.HasPrefix(key, "hel_ai_"):
		fmt.Fprintf(r.out, "  %s✗ that is an AI Gateway key (hel_ai_...); the balance needs a Helipod API key (hel_...). Nothing saved%s\n", red, reset)
		return ""
	case !strings.HasPrefix(key, "hel_") || strings.ContainsAny(key, " \t\r\n"):
		fmt.Fprintf(r.out, "  %s✗ that does not look like a Helipod API key (expected hel_...), nothing saved%s\n", red, reset)
		return ""
	}
	r.credit.SetKey(key)
	return key
}

func (r *REPL) saveManagementKey(key string) {
	if r.saveSettings == nil {
		return
	}
	path, err := r.saveSettings(map[string]string{managementKeyName: key})
	if err != nil {
		fmt.Fprintf(r.out, "  %s✗ save failed (used for this session only): %v%s\n", red, err, reset)
		return
	}
	fmt.Fprintf(r.out, "  %s✓ Helipod API key saved to %s (mode 600)%s\n", green, path, reset)
}

func (r *REPL) printCredit(rep credit.Report) {
	cur := func(v float64) string { return money(rep.Currency, v) }
	fmt.Fprintf(r.out, "\n%sAI balance%s %s(Helipod)%s\n", bold, reset, dim, reset)
	if b := rep.Balance; b != nil {
		col := green
		if b.Available <= 0 {
			col = red
		}
		fmt.Fprintf(r.out, "  Available    %s%s%s\n", col, cur(b.Available), reset)
		fmt.Fprintf(r.out, "  %sbalance %s · free credit %s · held %s · wallet %s%s\n", dim, cur(b.Balance), cur(b.FreeCredit), cur(b.Held), cur(b.Wallet), reset)
	} else {
		fmt.Fprintf(r.out, "  %snot shown: %s%s\n", yellow, rep.BalanceNote, reset)
	}

	fmt.Fprintf(r.out, "\n%sThis month%s %s", bold, reset, cur(rep.MonthCharge))
	if rep.MonthSaved > 0 {
		fmt.Fprintf(r.out, " %s(saved %s)%s", green, cur(rep.MonthSaved), reset)
	}
	fmt.Fprintln(r.out)
	if len(rep.MonthModels) == 0 {
		fmt.Fprintf(r.out, "  %sno requests yet%s\n", dim, reset)
	} else {
		rows := [][]string{{"MODEL", "REQUESTS", "INPUT", "CACHED", "OUTPUT", "CHARGE"}}
		for _, m := range rep.MonthModels {
			rows = append(rows, []string{m.Model, fmt.Sprint(m.Requests), compact(int(m.Input)), compact(int(m.Cached)), compact(int(m.Output)), cur(m.Charge)})
		}
		r.table(rows, false)
	}

	if p := rep.Period; p != nil {
		fmt.Fprintf(r.out, "\n%sLast %d days%s %s · %d requests (%d errors) · %s in / %s out\n", bold, p.Days, reset,
			cur(p.Charge), p.Requests, p.Errors, compact(int(p.Input)), compact(int(p.Output)))
	}
	fmt.Fprintln(r.out)
}

func compact(n int) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 10_000:
		return fmt.Sprintf("%.1fK", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// money formats an amount. IDR uses Indonesian grouping (Rp 15.230), with two
// decimals only below Rp 10 since small requests cost fractions of a rupiah.
func money(currency string, v float64) string {
	if currency != "" && currency != "IDR" {
		return fmt.Sprintf("%s %.2f", currency, v)
	}
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	if v > 0 && v < 10 {
		return sign + "Rp " + strings.Replace(fmt.Sprintf("%.2f", v), ".", ",", 1)
	}
	digits := fmt.Sprintf("%.0f", math.Round(v))
	var b strings.Builder
	for i, c := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	return sign + "Rp " + b.String()
}

// table prints rows with the first column left-aligned and numbers right-aligned.
// When lastLeft is set the final column is text and left-aligned too. The first row is a dim header.
func (r *REPL) table(rows [][]string, lastLeft bool) {
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, c := range row {
			widths[i] = max(widths[i], len([]rune(c)))
		}
	}
	for n, row := range rows {
		var b strings.Builder
		b.WriteString("  ")
		for i, c := range row {
			pad := strings.Repeat(" ", widths[i]-len([]rune(c)))
			if i == 0 || (lastLeft && i == len(row)-1) {
				b.WriteString(c + pad)
			} else {
				b.WriteString(pad + c)
			}
			if i < len(row)-1 {
				b.WriteString("  ")
			}
		}
		line := strings.TrimRight(b.String(), " ")
		if n == 0 {
			line = dim + line + reset
		}
		fmt.Fprintln(r.out, line)
	}
}
