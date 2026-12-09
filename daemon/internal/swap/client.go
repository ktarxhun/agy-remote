package swap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const defaultLimitsCooldown = 60 * time.Second

var (
	// ErrEmptyAccount is returned when Switch receives an empty account identifier.
	ErrEmptyAccount = errors.New("swap: account must not be empty")
	// ErrInvalidAccount is returned when Switch receives a flag-like account identifier.
	ErrInvalidAccount = errors.New("swap: account must not start with '-'")
)

// ExecRunner invokes the local agy-swap binary using os/exec.
type ExecRunner struct {
	binPath string
}

// NewExecRunner constructs an ExecRunner. When binPath is empty, it looks up
// agy-swap on PATH and falls back to $HOME/.local/bin/agy-swap.
func NewExecRunner(binPath string) *ExecRunner {
	return &ExecRunner{binPath: resolveBinaryPath(binPath)}
}

// BinPath returns the resolved agy-swap binary path.
func (r *ExecRunner) BinPath() string {
	if r == nil || r.binPath == "" {
		return resolveBinaryPath("")
	}
	return r.binPath
}

// Run executes agy-swap with args under ctx and returns stdout bytes.
func (r *ExecRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	bin := r.BinPath()
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return stdout.Bytes(), fmt.Errorf("exec %s %s: %w: %s", filepath.Base(bin), strings.Join(args, " "), err, detail)
		}
		return stdout.Bytes(), fmt.Errorf("exec %s %s: %w", filepath.Base(bin), strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

func resolveBinaryPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	if p, err := exec.LookPath("agy-swap"); err == nil && p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidate := filepath.Join(home, ".local", "bin", "agy-swap")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return "agy-swap"
}

// Client serializes agy-swap CLI invocations (max_concurrency: 1) and enforces
// safe-polling cooldown rules for live quota refreshes.
type Client struct {
	mu             sync.Mutex
	runner         CmdRunner
	now            func() time.Time
	cooldown       time.Duration
	lastLimitsAt   time.Time
	cachedSnapshot Snapshot
	hasSnapshot    bool
	snapshotStale  bool
}

// NewClient constructs a policy-compliant agy-swap Client. When runner is nil,
// it defaults to NewExecRunner("").
func NewClient(runner CmdRunner) *Client {
	if runner == nil {
		runner = NewExecRunner("")
	}
	return &Client{
		runner:   runner,
		now:      time.Now,
		cooldown: defaultLimitsCooldown,
	}
}

// GetSnapshot reads the current account list, auto-swap circuit-breaker status,
// and safest recommendation from agy-swap extended JSON commands.
func (c *Client) GetSnapshot(ctx context.Context) (Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.readSnapshotLocked(ctx)
}

// RefreshLimits runs `agy-swap limits` at most once per 60-second safe-polling
// cooldown window, returning the cached snapshot if called again within cooldown.
func (c *Client) RefreshLimits(ctx context.Context) (Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	inCooldown := !c.lastLimitsAt.IsZero() && now.Sub(c.lastLimitsAt) < c.cooldown
	if inCooldown {
		if c.hasSnapshot && !c.snapshotStale {
			return cloneSnapshot(c.cachedSnapshot), nil
		}
		return c.readSnapshotLocked(ctx)
	}

	if _, err := c.runner.Run(ctx, "limits"); err != nil {
		return Snapshot{}, fmt.Errorf("swap: limits: %w", err)
	}
	c.lastLimitsAt = c.now()
	c.snapshotStale = true

	return c.readSnapshotLocked(ctx)
}

// Switch switches the active agy-swap account and returns a refreshed Snapshot.
func (c *Client) Switch(ctx context.Context, account string) (Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	acct := strings.TrimSpace(account)
	if acct == "" {
		return Snapshot{}, ErrEmptyAccount
	}
	if strings.HasPrefix(acct, "-") {
		return Snapshot{}, ErrInvalidAccount
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, err := c.runner.Run(ctx, "switch", acct); err != nil {
		return Snapshot{}, fmt.Errorf("swap: switch: %w", err)
	}
	c.snapshotStale = true
	return c.readSnapshotLocked(ctx)
}

// Next rotates to the next eligible account via `agy-swap next` and returns a
// refreshed Snapshot.
func (c *Client) Next(ctx context.Context) (Snapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, err := c.runner.Run(ctx, "next"); err != nil {
		return Snapshot{}, fmt.Errorf("swap: next: %w", err)
	}
	c.snapshotStale = true
	return c.readSnapshotLocked(ctx)
}

func (c *Client) readSnapshotLocked(ctx context.Context) (Snapshot, error) {
	var rawAccounts []rawAccount
	if err := c.runJSON(ctx, &rawAccounts, true, "account", "list", "--json"); err != nil {
		return Snapshot{}, err
	}

	var rawStatus rawAutoSwapStatus
	if err := c.runJSON(ctx, &rawStatus, false, "auto-swap", "status", "--json"); err != nil {
		return Snapshot{}, err
	}

	var rawRec rawRecommendData
	if err := c.runJSON(ctx, &rawRec, false, "recommend", "--json"); err != nil {
		return Snapshot{}, err
	}

	snap := Snapshot{
		ProAccounts:  make([]AccountQuota, 0),
		FreeAccounts: make([]AccountQuota, 0),
		AutoSwap: AutoSwapStatus{
			Enabled:               rawStatus.Enabled,
			Mode:                  rawStatus.Mode,
			HandoffMode:           rawStatus.HandoffMode,
			TierPolicy:            rawStatus.TierPolicy,
			ExcludeFreeTier:       rawStatus.ExcludeFreeTier,
			CircuitOpen:           rawStatus.CircuitOpen,
			CircuitReason:         rawStatus.CircuitReason,
			DwellRemainingSeconds: rawStatus.DwellRemainingSeconds,
			MinDwellSeconds:       rawStatus.MinDwellSeconds,
			Swaps1h:               rawStatus.Swaps1h,
			MaxSwapsPerHour:       rawStatus.MaxSwapsPerHour,
			Swaps24h:              rawStatus.Swaps24h,
			MaxSwapsPerDay:        rawStatus.MaxSwapsPerDay,
			LastSwapEmail:         rawStatus.LastSwapEmail,
		},
		FetchedAt: c.now().UTC(),
	}
	if rawRec.Selected != nil {
		snap.RecommendedEmail = rawRec.Selected.Email
	}

	for _, ra := range rawAccounts {
		acct := convertAccount(ra)
		if acct.Active && snap.ActiveEmail == "" {
			snap.ActiveEmail = acct.Email
		}
		if acct.IsPro {
			snap.ProAccounts = append(snap.ProAccounts, acct)
		} else {
			snap.FreeAccounts = append(snap.FreeAccounts, acct)
		}
	}

	c.cachedSnapshot = cloneSnapshot(snap)
	c.hasSnapshot = true
	c.snapshotStale = false
	return snap, nil
}

func (c *Client) runJSON(ctx context.Context, out any, allowNull bool, args ...string) error {
	raw, runErr := c.runner.Run(ctx, args...)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 {
		var env envelope
		if jsonErr := json.Unmarshal(trimmed, &env); jsonErr == nil && (env.Command != "" || env.SchemaVersion != 0 || env.Error != "" || len(env.Data) > 0) {
			if !env.OK {
				msg := strings.TrimSpace(env.Error)
				if msg == "" {
					msg = "command returned ok=false"
				}
				if runErr != nil {
					return fmt.Errorf("swap: %s: %s (%w)", envLabel(env.Command, args), msg, runErr)
				}
				return fmt.Errorf("swap: %s: %s", envLabel(env.Command, args), msg)
			}
			if runErr != nil {
				return fmt.Errorf("swap: %s failed: %w", envLabel(env.Command, args), runErr)
			}
			dataTrimmed := bytes.TrimSpace(env.Data)
			if len(dataTrimmed) == 0 || (!allowNull && bytes.Equal(dataTrimmed, []byte("null"))) {
				return fmt.Errorf("swap: %s returned empty data", envLabel(env.Command, args))
			}
			if err := json.Unmarshal(dataTrimmed, out); err != nil {
				return fmt.Errorf("swap: decode %s data: %w", envLabel(env.Command, args), err)
			}
			return nil
		}
	}
	if runErr != nil {
		return fmt.Errorf("swap: run %s: %w", strings.Join(args, " "), runErr)
	}
	return fmt.Errorf("swap: invalid JSON envelope for %s", strings.Join(args, " "))
}

func cloneSnapshot(s Snapshot) Snapshot {
	cp := s
	cp.ProAccounts = cloneAccounts(s.ProAccounts)
	cp.FreeAccounts = cloneAccounts(s.FreeAccounts)
	return cp
}

func cloneAccounts(src []AccountQuota) []AccountQuota {
	if src == nil {
		return make([]AccountQuota, 0)
	}
	out := make([]AccountQuota, len(src))
	for i, a := range src {
		out[i] = a
		if a.Groups == nil {
			out[i].Groups = make([]QuotaGroup, 0)
			continue
		}
		groups := make([]QuotaGroup, len(a.Groups))
		for j, g := range a.Groups {
			groups[j] = g
			if g.Buckets == nil {
				groups[j].Buckets = make([]QuotaBucket, 0)
			} else {
				buckets := make([]QuotaBucket, len(g.Buckets))
				copy(buckets, g.Buckets)
				groups[j].Buckets = buckets
			}
		}
		out[i].Groups = groups
	}
	return out
}

func envLabel(cmd string, args []string) string {
	if cmd != "" {
		return cmd
	}
	return strings.Join(args, " ")
}

func convertAccount(ra rawAccount) AccountQuota {
	acct := AccountQuota{
		Email:       ra.Email,
		MaskedEmail: maskEmail(ra.Email),
		Name:        ra.Name,
		Active:      ra.Active,
		Protected:   ra.Protected,
		HasToken:    ra.HasToken,
		Groups:      make([]QuotaGroup, 0),
	}
	if ra.Quota == nil {
		return acct
	}

	acct.ObservedAt = ra.Quota.ObservedAt
	acct.TierID = ra.Quota.Tier.ID
	acct.TierName = ra.Quota.Tier.Name
	acct.IsPro = isProTier(ra.Quota.Tier.ID)
	acct.Groups = make([]QuotaGroup, 0, len(ra.Quota.Groups))
	for _, rg := range ra.Quota.Groups {
		buckets := make([]QuotaBucket, 0, len(rg.Buckets))
		for _, rb := range rg.Buckets {
			buckets = append(buckets, QuotaBucket{
				ID:                rb.ID,
				Name:              rb.Name,
				RemainingFraction: rb.RemainingFraction,
				ResetAt:           rb.ResetAt,
				Window:            rb.Window,
			})
		}
		acct.Groups = append(acct.Groups, QuotaGroup{
			ID:      rg.ID,
			Name:    rg.Name,
			Buckets: buckets,
		})
	}
	return acct
}

func isProTier(tierID string) bool {
	lower := strings.ToLower(strings.TrimSpace(tierID))
	if lower == "" || strings.Contains(lower, "free") {
		return false
	}
	return lower == "g1-pro-tier" || strings.Contains(lower, "pro") || strings.Contains(lower, "ultra")
}

func maskEmail(email string) string {
	email = strings.TrimSpace(email)
	if email == "" {
		return ""
	}
	at := strings.IndexByte(email, '@')
	if at < 0 {
		runes := []rune(email)
		if len(runes) <= 2 {
			return "***"
		}
		return string(runes[:2]) + "***"
	}
	local := []rune(email[:at])
	domain := email[at+1:]
	switch len(local) {
	case 0, 1:
		return "***@" + domain
	case 2:
		return string(local[:1]) + "***@" + domain
	default:
		return string(local[:2]) + "***@" + domain
	}
}
