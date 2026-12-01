package schedule

import "time"

// Tick is the interval for polling and rechecking Agent capacity.
const Tick = time.Minute

// Quota records the observed usage and capacity for one account.
type Quota struct {
	UsedPercent *float64
	ResetsAt    *int64
	ReadAt      int64
	Spare       bool
}

// Exhausted reports whether a known quota has reached its limit.
func (quota Quota) Exhausted() bool {
	return quota.UsedPercent != nil && *quota.UsedPercent >= 100
}

// RecheckAt returns the next quota check as Unix milliseconds.
func (quota Quota) RecheckAt(now int64) int64 {
	if quota.ResetsAt != nil {
		return *quota.ResetsAt + (5 * time.Second).Milliseconds()
	}
	return now + (15 * time.Minute).Milliseconds()
}

// AllowsParallel reports whether another run for a busy Agent may start this poll.
func (quota Quota) AllowsParallel(startedThisPoll bool) bool {
	return quota.Spare && !startedThisPoll
}

// Timing contains the persisted deadlines and quota information relevant to admission.
type Timing struct {
	NotBefore *float64
	CheckAt   *int64
	ResetsAt  *int64
	CreatedAt int64
	UpdatedAt int64
	Resume    bool
	HasError  bool
}

// IsQuotaDelay reports whether a resume deadline was set from a known quota reset.
func (timing Timing) IsQuotaDelay() bool {
	return timing.Resume && timing.ResetsAt != nil && timing.NotBefore != nil &&
		*timing.NotBefore == float64(*timing.ResetsAt+(5*time.Second).Milliseconds())
}

// TimingDecision describes the deadline to release or clear before attempting a run.
// Wait applies if the deadline is left in place.
type TimingDecision struct {
	ReleaseQuotaDelay bool
	ClearQuotaWait    bool
	Wait              bool
}

// Decide evaluates the run's deadlines using an observed quota and the current time.
func (timing Timing) Decide(now int64, quota Quota) TimingDecision {
	if timing.NotBefore != nil && *timing.NotBefore > float64(now) {
		if timing.IsQuotaDelay() && quota.ReadAt > timing.CreatedAt && quota.UsedPercent != nil && !quota.Exhausted() {
			return TimingDecision{ReleaseQuotaDelay: true}
		}
		return TimingDecision{Wait: true}
	}
	if timing.CheckAt == nil {
		return TimingDecision{}
	}
	return TimingDecision{
		ClearQuotaWait: !timing.HasError && quota.ReadAt >= timing.UpdatedAt &&
			quota.UsedPercent != nil && *quota.UsedPercent < 100,
		Wait: *timing.CheckAt > now,
	}
}
