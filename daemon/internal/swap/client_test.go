package swap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedCall struct {
	args []string
}

type fakeRunner struct {
	mu          sync.Mutex
	calls       []recordedCall
	inFlight    atomic.Int32
	maxInFlight atomic.Int32
	handler     func(ctx context.Context, args ...string) ([]byte, error)
}

func (f *fakeRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	cur := f.inFlight.Add(1)
	for {
		prev := f.maxInFlight.Load()
		if cur <= prev || f.maxInFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.inFlight.Add(-1)

	cp := append([]string(nil), args...)
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{args: cp})
	f.mu.Unlock()

	if f.handler == nil {
		return nil, errors.New("unexpected runner invocation")
	}
	return f.handler(ctx, args...)
}

func (f *fakeRunner) recordedCalls() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = append([]string(nil), c.args...)
	}
	return out
}

func (f *fakeRunner) countCommand(prefix ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if len(c.args) >= len(prefix) && reflect.DeepEqual(c.args[:len(prefix)], prefix) {
			n++
		}
	}
	return n
}

const sampleAccountListJSON = `{
  "schema_version": 1,
  "command": "account list",
  "ok": true,
  "data": [
    {
      "active": false,
      "email": "free1@example.com",
      "has_token": true,
      "name": "Free Reserve 1",
      "protected": false,
      "secret_ref": "vault://free1",
      "quota": {
        "observed_at": "2026-12-08T19:37:21Z",
        "tier": {
          "id": "free-tier",
          "name": "Free"
        },
        "groups": [
          {
            "id": "gemini",
            "name": "Gemini",
            "buckets": [
              {
                "id": "gemini-weekly",
                "name": "Gemini Weekly",
                "remaining_fraction": 0,
                "reset_at": "2026-12-14T05:45:34Z",
                "window": "weekly"
              }
            ]
          }
        ]
      }
    },
    {
      "active": true,
      "email": "alice@gmail.com",
      "has_token": true,
      "name": "Pro Primary",
      "protected": true,
      "secret_ref": "vault://pro1",
      "quota": {
        "observed_at": "2026-12-08T19:37:15Z",
        "tier": {
          "id": "g1-pro-tier",
          "name": "Google One AI Pro"
        },
        "groups": [
          {
            "id": "gemini",
            "name": "Gemini",
            "buckets": [
              {
                "id": "gemini-weekly",
                "name": "Gemini Weekly",
                "remaining_fraction": 0.379,
                "reset_at": "2026-12-13T12:02:30Z",
                "window": "weekly"
              },
              {
                "id": "gemini-5h",
                "name": "Gemini 5h",
                "remaining_fraction": 1.0,
                "reset_at": "2026-12-09T00:37:17Z",
                "window": "5h"
              }
            ]
          },
          {
            "id": "third_party",
            "name": "Third Party",
            "buckets": [
              {
                "id": "3p-weekly",
                "name": "3P Weekly",
                "remaining_fraction": 0.807,
                "reset_at": "2026-12-14T23:37:44Z",
                "window": "weekly"
              }
            ]
          }
        ]
      }
    },
    {
      "active": false,
      "email": "ab@gmail.com",
      "has_token": true,
      "name": "Pro Backup",
      "protected": false,
      "secret_ref": "vault://pro2",
      "quota": {
        "observed_at": "2026-12-08T19:37:18Z",
        "tier": {
          "id": "g1-pro-tier",
          "name": "Google One AI Pro"
        },
        "groups": [
          {
            "id": "gemini",
            "name": "Gemini",
            "buckets": [
              {
                "id": "gemini-5h",
                "name": "Gemini 5h",
                "remaining_fraction": 0.55,
                "reset_at": "2026-12-09T01:00:00Z",
                "window": "5h"
              }
            ]
          }
        ]
      }
    },
    {
      "active": false,
      "email": "z@example.com",
      "has_token": false,
      "name": "Free Reserve 2",
      "protected": false,
      "secret_ref": "vault://free2",
      "quota": {
        "observed_at": "2026-12-08T19:37:25Z",
        "tier": {
          "id": "free-tier",
          "name": "Free"
        },
        "groups": []
      }
    }
  ]
}`

const sampleAutoSwapStatusJSON = `{
  "schema_version": 1,
  "command": "auto-swap status",
  "ok": true,
  "data": {
    "circuit_open": false,
    "circuit_reason": "",
    "circuit_tripped_at": "",
    "dwell_remaining_seconds": 120,
    "enabled": true,
    "exclude_free_tier": true,
    "handoff_mode": "clean-summary",
    "last_swap_at": "2026-12-08T18:00:00Z",
    "last_swap_email": "ab@gmail.com",
    "max_swaps_per_day": 6,
    "max_swaps_per_hour": 2,
    "min_dwell_seconds": 900,
    "mode": "turn-boundary",
    "protected_accounts": null,
    "suspended_accounts": null,
    "swaps_1h": 1,
    "swaps_24h": 3,
    "switch_in_pct": 25,
    "switch_out_pct": 5,
    "tier_policy": "same-tier-first"
  }
}`

const sampleRecommendJSON = `{
  "schema_version": 1,
  "command": "recommend",
  "ok": true,
  "data": {
    "applied": false,
    "profile": "",
    "selected": {
      "email": "ab@gmail.com",
      "name": "Pro Backup",
      "score": 220,
      "ready": true,
      "remaining_pct": 55.0,
      "family": "gemini",
      "reasons": ["gemini has 55.0% remaining"]
    },
    "candidates": []
  }
}`

func TestGetSnapshotParsesRealEnvelopeAndGroupsProVsFree(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			key := strings.Join(args, " ")
			switch key {
			case "account list --json":
				return []byte(sampleAccountListJSON), nil
			case "auto-swap status --json":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend --json":
				return []byte(sampleRecommendJSON), nil
			default:
				return nil, fmt.Errorf("unexpected command: %s", key)
			}
		},
	}

	client := NewClient(runner)
	client.now = func() time.Time { return now }

	snap, err := client.GetSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetSnapshot failed: %v", err)
	}

	wantCalls := [][]string{
		{"account", "list", "--json"},
		{"auto-swap", "status", "--json"},
		{"recommend", "--json"},
	}
	if gotCalls := runner.recordedCalls(); !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("calls = %v, want %v", gotCalls, wantCalls)
	}

	if snap.ActiveEmail != "alice@gmail.com" {
		t.Fatalf("ActiveEmail = %q, want %q", snap.ActiveEmail, "alice@gmail.com")
	}
	if snap.RecommendedEmail != "ab@gmail.com" {
		t.Fatalf("RecommendedEmail = %q, want %q", snap.RecommendedEmail, "ab@gmail.com")
	}
	if !snap.FetchedAt.Equal(now) {
		t.Fatalf("FetchedAt = %v, want %v", snap.FetchedAt, now)
	}

	if len(snap.ProAccounts) != 2 {
		t.Fatalf("len(ProAccounts) = %d, want 2", len(snap.ProAccounts))
	}
	if len(snap.FreeAccounts) != 2 {
		t.Fatalf("len(FreeAccounts) = %d, want 2", len(snap.FreeAccounts))
	}

	pro0 := snap.ProAccounts[0]
	if pro0.Email != "alice@gmail.com" || pro0.MaskedEmail != "al***@gmail.com" {
		t.Fatalf("pro0 email/masked = %q / %q", pro0.Email, pro0.MaskedEmail)
	}
	if !pro0.IsPro || !pro0.Active || !pro0.Protected || !pro0.HasToken {
		t.Fatalf("pro0 flags = %+v, want all true", pro0)
	}
	if pro0.TierID != "g1-pro-tier" || pro0.TierName != "Google One AI Pro" {
		t.Fatalf("pro0 tier = %q / %q", pro0.TierID, pro0.TierName)
	}
	if pro0.ObservedAt != "2026-12-08T19:37:15Z" {
		t.Fatalf("pro0 ObservedAt = %q", pro0.ObservedAt)
	}
	if len(pro0.Groups) != 2 || len(pro0.Groups[0].Buckets) != 2 {
		t.Fatalf("pro0 groups = %+v", pro0.Groups)
	}
	if pro0.Groups[0].Buckets[0].RemainingFraction != 0.379 || pro0.Groups[0].Buckets[0].Window != "weekly" {
		t.Fatalf("pro0 bucket0 = %+v", pro0.Groups[0].Buckets[0])
	}

	pro1 := snap.ProAccounts[1]
	if pro1.MaskedEmail != "a***@gmail.com" {
		t.Fatalf("pro1 MaskedEmail = %q, want %q", pro1.MaskedEmail, "a***@gmail.com")
	}

	free0 := snap.FreeAccounts[0]
	if free0.Email != "free1@example.com" || free0.MaskedEmail != "fr***@example.com" || free0.IsPro {
		t.Fatalf("free0 = %+v", free0)
	}
	free1 := snap.FreeAccounts[1]
	if free1.MaskedEmail != "***@example.com" || free1.HasToken {
		t.Fatalf("free1 = %+v", free1)
	}

	wantAutoSwap := AutoSwapStatus{
		Enabled:               true,
		Mode:                  "turn-boundary",
		HandoffMode:           "clean-summary",
		TierPolicy:            "same-tier-first",
		ExcludeFreeTier:       true,
		CircuitOpen:           false,
		CircuitReason:         "",
		DwellRemainingSeconds: 120,
		MinDwellSeconds:       900,
		Swaps1h:               1,
		MaxSwapsPerHour:       2,
		Swaps24h:              3,
		MaxSwapsPerDay:        6,
		LastSwapEmail:         "ab@gmail.com",
	}
	if !reflect.DeepEqual(snap.AutoSwap, wantAutoSwap) {
		t.Fatalf("AutoSwap = %+v, want %+v", snap.AutoSwap, wantAutoSwap)
	}
}

func TestRefreshLimitsHonorsSafePollingCooldown(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	var limitsRuns int
	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			for _, a := range args {
				if args[0] == "limits" && a == "--json" {
					return nil, errors.New("--json must never be passed to limits")
				}
			}
			switch strings.Join(args, " ") {
			case "limits":
				limitsRuns++
				return []byte("refreshed\n"), nil
			case "account list --json":
				return []byte(sampleAccountListJSON), nil
			case "auto-swap status --json":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend --json":
				return []byte(sampleRecommendJSON), nil
			default:
				return nil, fmt.Errorf("unexpected command: %v", args)
			}
		},
	}

	client := NewClient(runner)
	client.now = func() time.Time { return now }

	// Reading cached local snapshot must not suppress the first live RefreshLimits call.
	if _, err := client.GetSnapshot(context.Background()); err != nil {
		t.Fatalf("initial GetSnapshot failed: %v", err)
	}
	if limitsRuns != 0 {
		t.Fatalf("GetSnapshot must not invoke limits, got %d", limitsRuns)
	}

	first, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("first RefreshLimits failed: %v", err)
	}
	if limitsRuns != 1 {
		t.Fatalf("limitsRuns after first call = %d, want 1", limitsRuns)
	}
	if !first.FetchedAt.Equal(now) {
		t.Fatalf("first.FetchedAt = %v, want %v", first.FetchedAt, now)
	}

	callsAfterFirst := len(runner.recordedCalls())

	// Advance 30 seconds (still inside 60s safe-polling cooldown).
	now = now.Add(30 * time.Second)
	second, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("second RefreshLimits failed: %v", err)
	}
	if limitsRuns != 1 {
		t.Fatalf("limitsRuns inside cooldown = %d, want 1", limitsRuns)
	}
	if len(runner.recordedCalls()) != callsAfterFirst {
		t.Fatalf("expected second call inside cooldown not to invoke runner; calls grew from %d to %d", callsAfterFirst, len(runner.recordedCalls()))
	}
	if !reflect.DeepEqual(second, first) {
		t.Fatalf("cached snapshot mismatch: got %+v, want %+v", second, first)
	}

	// Advance past 60 seconds total from first refresh.
	now = now.Add(30 * time.Second)
	third, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("third RefreshLimits failed: %v", err)
	}
	if limitsRuns != 2 {
		t.Fatalf("limitsRuns after cooldown = %d, want 2", limitsRuns)
	}
	if !third.FetchedAt.Equal(now) {
		t.Fatalf("third.FetchedAt = %v, want %v", third.FetchedAt, now)
	}
}

func TestSwitchAndNextInvokeExactSubcommands(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 5, 0, 0, time.UTC)
	activeEmail := "alice@gmail.com"

	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			switch args[0] {
			case "switch":
				if len(args) != 2 {
					return nil, fmt.Errorf("unexpected switch args: %v", args)
				}
				activeEmail = args[1]
				return []byte("switched\n"), nil
			case "next":
				if len(args) != 1 {
					return nil, fmt.Errorf("unexpected next args: %v", args)
				}
				activeEmail = "pro3@example.com"
				return []byte("rotated\n"), nil
			case "account":
				return []byte(fmt.Sprintf(`{
                  "schema_version": 1,
                  "command": "account list",
                  "ok": true,
                  "data": [
                    {
                      "active": true,
                      "email": %q,
                      "has_token": true,
                      "name": "Switched",
                      "protected": false,
                      "quota": {"observed_at": "2026-12-08T20:05:00Z", "tier": {"id": "g1-pro-tier", "name": "Pro"}, "groups": []}
                    }
                  ]
                }`, activeEmail)), nil
			case "auto-swap":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend":
				return []byte(sampleRecommendJSON), nil
			default:
				return nil, fmt.Errorf("unexpected args: %v", args)
			}
		},
	}

	client := NewClient(runner)
	client.now = func() time.Time { return now }

	swapped, err := client.Switch(context.Background(), "acct")
	if err != nil {
		t.Fatalf("Switch failed: %v", err)
	}
	if swapped.ActiveEmail != "acct" {
		t.Fatalf("swapped.ActiveEmail = %q, want %q", swapped.ActiveEmail, "acct")
	}

	nextSnap, err := client.Next(context.Background())
	if err != nil {
		t.Fatalf("Next failed: %v", err)
	}
	if nextSnap.ActiveEmail != "pro3@example.com" {
		t.Fatalf("nextSnap.ActiveEmail = %q, want %q", nextSnap.ActiveEmail, "pro3@example.com")
	}

	wantCalls := [][]string{
		{"switch", "acct"},
		{"account", "list", "--json"},
		{"auto-swap", "status", "--json"},
		{"recommend", "--json"},
		{"next"},
		{"account", "list", "--json"},
		{"auto-swap", "status", "--json"},
		{"recommend", "--json"},
	}
	if got := runner.recordedCalls(); !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("calls = %v, want %v", got, wantCalls)
	}
}

func TestGetSnapshotHandlesNullQuotaAndNullRecommendation(t *testing.T) {
	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "account list --json":
				return []byte(`{
                  "schema_version": 1,
                  "command": "account list",
                  "ok": true,
                  "data": [
                    {"active": true, "email": "newacct@example.com", "has_token": false, "name": "New", "protected": false, "quota": null}
                  ]
                }`), nil
			case "auto-swap status --json":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend --json":
				return []byte(`{"schema_version": 1, "command": "recommend", "ok": true, "data": {"applied": false, "profile": "", "selected": null, "candidates": []}}`), nil
			default:
				return nil, fmt.Errorf("unexpected command: %v", args)
			}
		},
	}

	client := NewClient(runner)
	snap, err := client.GetSnapshot(context.Background())
	if err != nil {
		t.Fatalf("GetSnapshot failed: %v", err)
	}
	if len(snap.ProAccounts) != 0 || len(snap.FreeAccounts) != 1 {
		t.Fatalf("pro=%d free=%d, want 0/1", len(snap.ProAccounts), len(snap.FreeAccounts))
	}
	if snap.FreeAccounts[0].TierID != "" || len(snap.FreeAccounts[0].Groups) != 0 {
		t.Fatalf("unexpected null quota mapping: %+v", snap.FreeAccounts[0])
	}
	if snap.RecommendedEmail != "" {
		t.Fatalf("RecommendedEmail = %q, want empty", snap.RecommendedEmail)
	}
}

func TestRefreshLimitsCooldownAfterPartialReadFailure(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 2, 0, 0, time.UTC)
	var failAccountList atomic.Bool
	failAccountList.Store(true)

	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "limits":
				return []byte("refreshed\n"), nil
			case "account list --json":
				if failAccountList.Load() {
					return nil, errors.New("transient read error")
				}
				return []byte(`{"schema_version": 1, "command": "account list", "ok": true, "data": null}`), nil
			case "auto-swap status --json":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend --json":
				return []byte(`{"schema_version": 1, "command": "recommend", "ok": true, "data": {"applied": false, "profile": "", "selected": null, "candidates": []}}`), nil
			default:
				return nil, fmt.Errorf("unexpected command: %v", args)
			}
		},
	}

	client := NewClient(runner)
	client.now = func() time.Time { return now }

	if _, err := client.RefreshLimits(context.Background()); err == nil {
		t.Fatal("expected transient read error on first RefreshLimits")
	}

	// Within 60s cooldown, retry must recover local JSON state without hitting upstream `limits` again.
	now = now.Add(10 * time.Second)
	failAccountList.Store(false)
	snap, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("retry RefreshLimits failed: %v", err)
	}
	if got := runner.countCommand("limits"); got != 1 {
		t.Fatalf("limits count = %d, want 1 (must honor cooldown after successful limits)", got)
	}
	if len(snap.ProAccounts) != 0 || len(snap.FreeAccounts) != 0 {
		t.Fatalf("expected empty account slices for null data, got pro=%d free=%d", len(snap.ProAccounts), len(snap.FreeAccounts))
	}
}

func TestSwitchAndNextMarkSnapshotStaleOnPartialReadFailure(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 3, 0, 0, time.UTC)
	activeEmail := "pro1@example.com"
	var failAccountList atomic.Bool

	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			switch args[0] {
			case "limits":
				return []byte("refreshed\n"), nil
			case "switch":
				activeEmail = args[1]
				return []byte("switched\n"), nil
			case "next":
				activeEmail = "pro3@example.com"
				return []byte("rotated\n"), nil
			case "account":
				if failAccountList.Load() {
					return nil, errors.New("transient account read error")
				}
				return []byte(fmt.Sprintf(`{
                  "schema_version": 1,
                  "command": "account list",
                  "ok": true,
                  "data": [
                    {
                      "active": true,
                      "email": %q,
                      "has_token": true,
                      "name": "Active",
                      "protected": false,
                      "quota": {"observed_at": "2026-12-08T20:03:00Z", "tier": {"id": "g1-pro-tier", "name": "Pro"}, "groups": []}
                    }
                  ]
                }`, activeEmail)), nil
			case "auto-swap":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend":
				return []byte(sampleRecommendJSON), nil
			default:
				return nil, fmt.Errorf("unexpected command: %v", args)
			}
		},
	}

	client := NewClient(runner)
	client.now = func() time.Time { return now }

	initial, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("initial RefreshLimits failed: %v", err)
	}
	if initial.ActiveEmail != "pro1@example.com" {
		t.Fatalf("initial.ActiveEmail = %q, want %q", initial.ActiveEmail, "pro1@example.com")
	}

	// Switch mutates active account on disk, then readSnapshotLocked fails.
	now = now.Add(10 * time.Second)
	failAccountList.Store(true)
	if _, err := client.Switch(context.Background(), "pro2@example.com"); err == nil {
		t.Fatal("expected Switch read error when account list fails")
	}

	// Follow-up RefreshLimits inside 60s cooldown must not return pre-switch cache.
	now = now.Add(5 * time.Second)
	failAccountList.Store(false)
	afterSwitch, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("RefreshLimits after Switch partial failure failed: %v", err)
	}
	if afterSwitch.ActiveEmail != "pro2@example.com" {
		t.Fatalf("afterSwitch.ActiveEmail = %q, want %q", afterSwitch.ActiveEmail, "pro2@example.com")
	}

	// Next mutates active account on disk, then readSnapshotLocked fails.
	now = now.Add(5 * time.Second)
	failAccountList.Store(true)
	if _, err := client.Next(context.Background()); err == nil {
		t.Fatal("expected Next read error when account list fails")
	}

	// Follow-up RefreshLimits inside 60s cooldown must not return pre-next cache.
	now = now.Add(5 * time.Second)
	failAccountList.Store(false)
	afterNext, err := client.RefreshLimits(context.Background())
	if err != nil {
		t.Fatalf("RefreshLimits after Next partial failure failed: %v", err)
	}
	if afterNext.ActiveEmail != "pro3@example.com" {
		t.Fatalf("afterNext.ActiveEmail = %q, want %q", afterNext.ActiveEmail, "pro3@example.com")
	}
	if got := runner.countCommand("limits"); got != 1 {
		t.Fatalf("limits count = %d, want 1 inside 60s cooldown", got)
	}
}

func TestValidationAndEnvelopeErrors(t *testing.T) {
	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			if args[0] == "limits" {
				return nil, errors.New("upstream 429")
			}
			return []byte(`{"schema_version": 1, "command": "auto-swap status", "ok": false, "error": "circuit open"}`), errors.New("exit status 1")
		},
	}

	client := NewClient(runner)

	if _, err := client.Switch(context.Background(), "   "); err == nil {
		t.Fatal("expected error for empty Switch account")
	}
	if _, err := client.Switch(context.Background(), "--help"); err == nil {
		t.Fatal("expected error for flag-like Switch account")
	}
	if len(runner.recordedCalls()) != 0 {
		t.Fatalf("expected zero runner calls on invalid Switch input, got %d", len(runner.recordedCalls()))
	}

	// RefreshLimits failure must not arm the cooldown or cache an empty snapshot.
	if _, err := client.RefreshLimits(context.Background()); err == nil || !strings.Contains(err.Error(), "upstream 429") {
		t.Fatalf("expected upstream 429 error, got %v", err)
	}
	if _, err := client.RefreshLimits(context.Background()); err == nil {
		t.Fatal("expected second RefreshLimits to still attempt limits after prior failure")
	}
	if runner.countCommand("limits") != 2 {
		t.Fatalf("limits count = %d, want 2 after error retry", runner.countCommand("limits"))
	}

	if _, err := client.GetSnapshot(context.Background()); err == nil || !strings.Contains(err.Error(), "circuit open") {
		t.Fatalf("expected envelope error 'circuit open', got %v", err)
	}
}

func TestConcurrentOperationsSerializeMaxConcurrencyOne(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 10, 0, 0, time.UTC)
	runner := &fakeRunner{
		handler: func(_ context.Context, args ...string) ([]byte, error) {
			time.Sleep(5 * time.Millisecond)
			switch args[0] {
			case "limits", "next", "switch":
				return []byte("ok\n"), nil
			case "account":
				return []byte(sampleAccountListJSON), nil
			case "auto-swap":
				return []byte(sampleAutoSwapStatusJSON), nil
			case "recommend":
				return []byte(sampleRecommendJSON), nil
			default:
				return nil, fmt.Errorf("unexpected: %v", args)
			}
		},
	}

	client := NewClient(runner)
	client.now = func() time.Time { return now }

	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.RefreshLimits(context.Background())
			errs <- err
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.GetSnapshot(context.Background())
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent call failed: %v", err)
		}
	}
	if got := runner.maxInFlight.Load(); got != 1 {
		t.Fatalf("maxInFlight = %d, want 1", got)
	}
	if got := runner.countCommand("limits"); got != 1 {
		t.Fatalf("concurrent RefreshLimits executed limits %d times, want 1", got)
	}
}

func TestExecRunnerResolvesBinaryAndExecutes(t *testing.T) {
	tmpDir := t.TempDir()
	localBinDir := filepath.Join(tmpDir, ".local", "bin")
	if err := os.MkdirAll(localBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(localBinDir, "agy-swap")
	script := "#!/bin/sh\nif [ \"$1\" = \"fail\" ]; then echo 'boom' >&2; exit 1; fi\necho \"$*\"\n"
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpDir)
	t.Setenv("PATH", "/nonexistent-dir")

	r := NewExecRunner("")
	if r.BinPath() != fakeBin {
		t.Fatalf("BinPath() = %q, want %q", r.BinPath(), fakeBin)
	}

	out, err := r.Run(context.Background(), "account", "list", "--json")
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if strings.TrimSpace(string(out)) != "account list --json" {
		t.Fatalf("stdout = %q", string(out))
	}

	if _, err := r.Run(context.Background(), "fail"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected stderr 'boom' in error, got %v", err)
	}

	// Verify PATH resolution takes precedence over $HOME/.local/bin fallback.
	pathBinDir := filepath.Join(tmpDir, "path-bin")
	if err := os.MkdirAll(pathBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	pathBin := filepath.Join(pathBinDir, "agy-swap")
	if err := os.WriteFile(pathBin, []byte("#!/bin/sh\necho path-bin\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathBinDir)
	rPath := NewExecRunner("")
	if rPath.BinPath() != pathBin {
		t.Fatalf("BinPath() from PATH = %q, want %q", rPath.BinPath(), pathBin)
	}
}

func TestLiveReadOnlyAgySwapSmoke(t *testing.T) {
	runner := NewExecRunner("")
	if _, err := os.Stat(runner.BinPath()); err != nil {
		t.Skipf("local agy-swap binary not available at %q: %v", runner.BinPath(), err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	client := NewClient(runner)
	snap, err := client.GetSnapshot(ctx)
	if err != nil {
		t.Fatalf("live read-only GetSnapshot failed: %v", err)
	}

	if len(snap.ProAccounts)+len(snap.FreeAccounts) == 0 {
		t.Fatal("expected at least one configured account from local agy-swap")
	}
	for _, acct := range append(append([]AccountQuota{}, snap.ProAccounts...), snap.FreeAccounts...) {
		if !strings.Contains(acct.MaskedEmail, "***") {
			t.Fatalf("MaskedEmail %q missing mask", acct.MaskedEmail)
		}
		if acct.Email != "" && acct.MaskedEmail == acct.Email {
			t.Fatalf("MaskedEmail did not mask account email")
		}
	}
	if snap.AutoSwap.MinDwellSeconds <= 0 {
		t.Fatalf("expected positive MinDwellSeconds from live agy-swap, got %d", snap.AutoSwap.MinDwellSeconds)
	}

	t.Logf("live agy-swap read-only smoke: pro=%d free=%d active_set=%v min_dwell=%ds",
		len(snap.ProAccounts), len(snap.FreeAccounts), snap.ActiveEmail != "", snap.AutoSwap.MinDwellSeconds)
}
