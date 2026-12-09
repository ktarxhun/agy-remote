// Package swap provides a policy-compliant Go adapter for the agy-swap CLI.
package swap

import (
	"context"
	"encoding/json"
	"time"
)

// CmdRunner executes agy-swap CLI subcommands and returns stdout bytes.
type CmdRunner interface {
	Run(ctx context.Context, args ...string) ([]byte, error)
}

// AccountQuota represents a configured Google Antigravity account and its
// most recently observed quota buckets.
type AccountQuota struct {
	Email       string       `json:"email"`
	MaskedEmail string       `json:"masked_email"`
	Name        string       `json:"name"`
	TierID      string       `json:"tier_id"`
	TierName    string       `json:"tier_name"`
	IsPro       bool         `json:"is_pro"`
	Active      bool         `json:"active"`
	Protected   bool         `json:"protected"`
	HasToken    bool         `json:"has_token"`
	ObservedAt  string       `json:"observed_at"`
	Groups      []QuotaGroup `json:"groups"`
}

// QuotaGroup groups quota buckets for one model family (such as gemini).
type QuotaGroup struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Buckets []QuotaBucket `json:"buckets"`
}

// QuotaBucket reports remaining fraction and reset timing for a quota window.
type QuotaBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetAt           string  `json:"reset_at"`
	Window            string  `json:"window"`
}

// AutoSwapStatus mirrors agy-swap auto-swap and circuit-breaker policy state.
type AutoSwapStatus struct {
	Enabled               bool   `json:"enabled"`
	Mode                  string `json:"mode"`
	HandoffMode           string `json:"handoff_mode"`
	TierPolicy            string `json:"tier_policy"`
	ExcludeFreeTier       bool   `json:"exclude_free_tier"`
	CircuitOpen           bool   `json:"circuit_open"`
	CircuitReason         string `json:"circuit_reason"`
	DwellRemainingSeconds int    `json:"dwell_remaining_seconds"`
	MinDwellSeconds       int    `json:"min_dwell_seconds"`
	Swaps1h               int    `json:"swaps_1h"`
	MaxSwapsPerHour       int    `json:"max_swaps_per_hour"`
	Swaps24h              int    `json:"swaps_24h"`
	MaxSwapsPerDay        int    `json:"max_swaps_per_day"`
	LastSwapEmail         string `json:"last_swap_email"`
}

// Snapshot is a normalized, policy-compliant view of agy-swap accounts,
// quotas, recommendations, and circuit-breaker status.
type Snapshot struct {
	ActiveEmail      string         `json:"active_email"`
	ProAccounts      []AccountQuota `json:"pro_accounts"`
	FreeAccounts     []AccountQuota `json:"free_accounts"`
	AutoSwap         AutoSwapStatus `json:"auto_swap"`
	RecommendedEmail string         `json:"recommended_email"`
	FetchedAt        time.Time      `json:"fetched_at"`
}

type envelope struct {
	SchemaVersion int             `json:"schema_version"`
	Command       string          `json:"command"`
	OK            bool            `json:"ok"`
	Error         string          `json:"error"`
	Data          json.RawMessage `json:"data"`
}

type rawAccount struct {
	Active    bool      `json:"active"`
	Email     string    `json:"email"`
	HasToken  bool      `json:"has_token"`
	Name      string    `json:"name"`
	Protected bool      `json:"protected"`
	Quota     *rawQuota `json:"quota"`
}

type rawQuota struct {
	ObservedAt string          `json:"observed_at"`
	Tier       rawTier         `json:"tier"`
	Groups     []rawQuotaGroup `json:"groups"`
}

type rawTier struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type rawQuotaGroup struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Buckets []rawQuotaBucket `json:"buckets"`
}

type rawQuotaBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	RemainingFraction float64 `json:"remaining_fraction"`
	ResetAt           string  `json:"reset_at"`
	Window            string  `json:"window"`
}

type rawAutoSwapStatus struct {
	Enabled               bool   `json:"enabled"`
	Mode                  string `json:"mode"`
	HandoffMode           string `json:"handoff_mode"`
	TierPolicy            string `json:"tier_policy"`
	ExcludeFreeTier       bool   `json:"exclude_free_tier"`
	CircuitOpen           bool   `json:"circuit_open"`
	CircuitReason         string `json:"circuit_reason"`
	DwellRemainingSeconds int    `json:"dwell_remaining_seconds"`
	MinDwellSeconds       int    `json:"min_dwell_seconds"`
	Swaps1h               int    `json:"swaps_1h"`
	MaxSwapsPerHour       int    `json:"max_swaps_per_hour"`
	Swaps24h              int    `json:"swaps_24h"`
	MaxSwapsPerDay        int    `json:"max_swaps_per_day"`
	LastSwapEmail         string `json:"last_swap_email"`
}

type rawRecommendData struct {
	Applied  bool                   `json:"applied"`
	Profile  string                 `json:"profile"`
	Selected *rawRecommendCandidate `json:"selected"`
}

type rawRecommendCandidate struct {
	Email string `json:"email"`
}
