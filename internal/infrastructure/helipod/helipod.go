// Package helipod reads the AI balance and spend from the Helipod Management API
// (https://api.helipod.io/api/ai). It needs a Helipod API key (hel_...) with the AI API
// enabled, not the AI Gateway key (hel_ai_...); the balance needs a whole-account key.
package helipod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/thisham/kodingin/internal/domain/credit"
)

// DefaultBaseURL is the Management API root for AI Gateway data.
const DefaultBaseURL = "https://api.helipod.io/api/ai"

type Client struct {
	base string
	key  string
	http *http.Client
}

func New(baseURL, key string) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), key: key, http: &http.Client{Timeout: 20 * time.Second}}
}

func (c *Client) SetKey(key string) { c.key = key }
func (c *Client) HasKey() bool      { return c.key != "" }

type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("helipod http %d: %s", e.Status, e.Message)
	}
	return fmt.Sprintf("helipod http %d", e.Status)
}

type overview struct {
	Balance       float64 `json:"balance"`
	Held          float64 `json:"held"`
	FreeCredit    float64 `json:"freeCredit"`
	Available     float64 `json:"available"`
	WalletBalance float64 `json:"walletBalance"`
	Currency      string  `json:"currency"`
}

type usageResp struct {
	ThisMonth struct {
		Charge  float64 `json:"charge"`
		Saved   float64 `json:"saved"`
		ByModel []struct {
			Model        string  `json:"model"`
			Requests     int64   `json:"requests"`
			InputTokens  int64   `json:"inputTokens"`
			CachedTokens int64   `json:"cachedTokens"`
			OutputTokens int64   `json:"outputTokens"`
			Charge       float64 `json:"charge"`
			Saved        float64 `json:"saved"`
		} `json:"byModel"`
	} `json:"thisMonth"`
	Currency string `json:"currency"`
}

type metricsResp struct {
	Totals struct {
		Requests     int64   `json:"requests"`
		Errors       int64   `json:"errors"`
		Charge       float64 `json:"charge"`
		InputTokens  int64   `json:"inputTokens"`
		CachedTokens int64   `json:"cachedTokens"`
		OutputTokens int64   `json:"outputTokens"`
	} `json:"totals"`
}

// Credit reads this month's usage (required), the 30-day metrics and the balance (both optional).
func (c *Client) Credit(ctx context.Context) (credit.Report, error) {
	if c.key == "" {
		return credit.Report{}, credit.ErrNoKey
	}
	var u usageResp
	if err := c.get(ctx, "/usage?limit=1", &u); err != nil {
		return credit.Report{}, err
	}
	rep := credit.Report{Currency: orDefault(u.Currency, "IDR"), MonthCharge: u.ThisMonth.Charge, MonthSaved: u.ThisMonth.Saved}
	for _, m := range u.ThisMonth.ByModel {
		rep.MonthModels = append(rep.MonthModels, credit.ModelSpend{Model: m.Model, Requests: m.Requests,
			Input: m.InputTokens, Cached: m.CachedTokens, Output: m.OutputTokens, Charge: m.Charge, Saved: m.Saved})
	}

	var m metricsResp
	if err := c.get(ctx, "/metrics?range=30d", &m); err == nil {
		t := m.Totals
		rep.Period = &credit.Period{Days: 30, Requests: t.Requests, Errors: t.Errors,
			Input: t.InputTokens, Cached: t.CachedTokens, Output: t.OutputTokens, Charge: t.Charge}
	}

	var o overview
	err := c.get(ctx, "/overview", &o)
	var ae *apiError
	switch {
	case err == nil:
		rep.Balance = &credit.Balance{Balance: o.Balance, Held: o.Held, FreeCredit: o.FreeCredit, Available: o.Available, Wallet: o.WalletBalance}
		if o.Currency != "" {
			rep.Currency = o.Currency
		}
	case errors.As(err, &ae) && ae.Code == "ACCOUNT_KEY_REQUIRED":
		rep.BalanceNote = "the balance needs a whole-account Helipod API key; this key is limited to one project"
	default:
		rep.BalanceNote = err.Error()
	}
	return rep, nil
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("helipod: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	var env struct {
		Success bool            `json:"success"`
		Data    json.RawMessage `json:"data"`
		Error   string          `json:"error"`
		Code    string          `json:"code"`
	}
	_ = json.Unmarshal(raw, &env)
	if resp.StatusCode == http.StatusUnauthorized {
		return credit.ErrNoKey
	}
	if resp.StatusCode != http.StatusOK || !env.Success {
		return &apiError{Status: resp.StatusCode, Code: env.Code, Message: env.Error}
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("helipod: unexpected response from %s", path)
	}
	return nil
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
