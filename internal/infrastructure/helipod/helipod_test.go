package helipod

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/thisham/kodingin/internal/domain/credit"
)

func server(t *testing.T, accountKey string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if key != accountKey && key != "hel_project" {
			w.WriteHeader(401)
			w.Write([]byte(`{"success":false,"error":"Invalid API key","code":"UNAUTHORIZED"}`))
			return
		}
		switch r.URL.Path {
		case "/api/ai/usage":
			w.Write([]byte(`{"success":true,"data":{"thisMonth":{"charge":15230.5,"saved":120,"byModel":[
				{"model":"glm-5.3","requests":412,"inputTokens":1210000,"cachedTokens":380000,"outputTokens":214000,"charge":15230.5,"saved":120}]},
				"requests":[],"currency":"IDR"}}`))
		case "/api/ai/metrics":
			if r.URL.Query().Get("range") != "30d" {
				t.Errorf("range = %s", r.URL.Query().Get("range"))
			}
			w.Write([]byte(`{"success":true,"data":{"totals":{"requests":500,"errors":5,"charge":18000,"inputTokens":1500000,"cachedTokens":400000,"outputTokens":250000}}}`))
		case "/api/ai/overview":
			if key != accountKey {
				w.WriteHeader(403)
				w.Write([]byte(`{"success":false,"error":"This needs a whole-account key","code":"ACCOUNT_KEY_REQUIRED"}`))
				return
			}
			w.Write([]byte(`{"success":true,"data":{"balance":85000,"held":1200,"freeCredit":10000,"available":93800,"walletBalance":482500,"currency":"IDR"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
}

func TestCredit(t *testing.T) {
	srv := server(t, "hel_account")
	defer srv.Close()

	for _, tt := range []struct {
		name, key   string
		wantErr     error
		wantBalance bool
	}{
		{"account key", "hel_account", nil, true},
		{"project key", "hel_project", nil, false},
		{"rejected", "hel_old", credit.ErrNoKey, false},
		{"missing", "", credit.ErrNoKey, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rep, err := New(srv.URL+"/api/ai/", tt.key).Credit(context.Background())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if rep.Currency != "IDR" || rep.MonthCharge != 15230.5 || len(rep.MonthModels) != 1 || rep.MonthModels[0].Requests != 412 {
				t.Fatalf("report = %+v", rep)
			}
			if rep.Period == nil || rep.Period.Requests != 500 || rep.Period.Days != 30 {
				t.Fatalf("period = %+v", rep.Period)
			}
			if (rep.Balance != nil) != tt.wantBalance {
				t.Fatalf("balance = %+v, note %q", rep.Balance, rep.BalanceNote)
			}
			if tt.wantBalance && rep.Balance.Available != 93800 {
				t.Fatalf("balance = %+v", rep.Balance)
			}
			if !tt.wantBalance && !strings.Contains(rep.BalanceNote, "whole-account") {
				t.Fatalf("note = %q", rep.BalanceNote)
			}
		})
	}
}

func TestCreditProductNotEnabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"success":false,"error":"This key does not have the AI API enabled","code":"PRODUCT_NOT_ALLOWED"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "hel_x").Credit(context.Background())
	if err == nil || !strings.Contains(err.Error(), "AI API enabled") {
		t.Fatalf("err = %v", err)
	}
}
