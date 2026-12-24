package console

import (
	"context"
	"errors"
	"time"

	"tosub2-go-port/internal/jobs"
	"tosub2-go-port/internal/replenish"
)

var (
	errPoolPipelineBusy       = errors.New("号池巡检仍在执行或等待结案，原配置保留")
	errPoolPipelineStorage    = errors.New("号池巡检记录无法可靠核实，自动操作已暂停")
	errPoolPipelineNotStarted = errors.New("本次号池操作确认尚未受理")
	errPoolRecovery           = errors.New("补号或调度回执暂时无法核实")
	errPoolLegacyCheck        = errors.New("旧版巡检未完成")
)

type poolPipelineConfiguration struct {
	Version                int              `json:"version"`
	Revision               int64            `json:"revision"`
	Target                 string           `json:"target"`
	Enabled                bool             `json:"enabled"`
	ConfigRevision         string           `json:"configRevision"`
	RepairOnly             bool             `json:"repairOnly,omitempty"`
	Policy                 replenish.Policy `json:"policy"`
	AutoReloginEnabled     bool             `json:"autoReloginEnabled"`
	ReloginFirst           bool             `json:"reloginFirst"`
	ExcludedPlanTypes      []string         `json:"excludedPlanTypes"`
	ReloginCooldownMinutes int              `json:"reloginCooldownMinutes"`
}

type poolPipelineMaintenance struct {
	OperationID string    `json:"operationId,omitempty"`
	Code        string    `json:"code,omitempty"`
	FinishedAt  time.Time `json:"finishedAt,omitzero"`
	NextAt      time.Time `json:"nextAt,omitzero"`
	Found       bool      `json:"found"`
	Waiting     bool      `json:"waiting"`
	Settled     bool      `json:"settled"`
	NeedsReview bool      `json:"needsReview"`
	// Legacy scheduled receipts retain their original immutable write scope.
	PolicyRevision int64  `json:"policyRevision,omitempty"`
	ConfigRevision string `json:"configRevision,omitempty"`
}

type poolPipelineDependencies struct {
	MaintenanceEnabled    func() bool
	Configuration         func(context.Context) (poolPipelineConfiguration, error)
	Guard                 func(context.Context, poolPipelineConfiguration) (func(), error)
	PlanRepairs           func(context.Context, poolPipelineConfiguration) (poolRepairPlan, error)
	DispatchRepair        func(context.Context, poolPipelineConfiguration, poolRepairCandidate, jobs.AutomationRef) (jobs.AutomaticChildState, error)
	ChildState            func(context.Context, jobs.AutomationRef) (jobs.AutomaticChildState, error)
	ConfirmChild          func(context.Context, jobs.AutomationRef) (jobs.AutomaticChildState, error)
	ChildInactive         func(context.Context, jobs.AutomationRef) (bool, error)
	Schedule              func(context.Context, string) (poolPipelineMaintenance, error)
	StartMaintenance      func(context.Context, poolPipelineConfiguration, string) (poolPipelineMaintenance, error)
	ResumeMaintenance     func(context.Context, poolPipelineConfiguration, poolPipelineMaintenance) (poolPipelineMaintenance, error)
	ResolveMaintenance    func(context.Context, poolPipelineConfiguration, poolPipelineMaintenance) (poolPipelineMaintenance, func(), error)
	ObserveRepairOnly     func(context.Context, poolPipelineConfiguration) (cpaMonitorSummary, error)
	ContinuePendingManual func(context.Context) error
	LegacyTick            func(context.Context) error
	LegacyScheduleDelay   func() time.Duration
	ResetLegacySchedule   func()
}

type poolPipelineChild struct {
	Candidate poolRepairCandidate      `json:"candidate"`
	Ref       jobs.AutomationRef       `json:"ref"`
	Admission string                   `json:"admission"`
	State     jobs.AutomaticChildState `json:"state"`
	Code      string                   `json:"code,omitempty"`
}

type poolPipelineCycle struct {
	ID            string                    `json:"id"`
	Configuration poolPipelineConfiguration `json:"configuration"`
	// Freeze the actual order separately from the user's saved preference.
	// Older maintenance-first journals must still validate on restart.
	RepairBeforeCleanup bool `json:"repairBeforeCleanup,omitempty"`
	// Only skipped 401s need extra IDs. Planned children already carry
	// theirs, and neither private list is included in public summaries.
	Skipped401IDs      poolSkipped401IDs       `json:"skipped401Ids,omitempty"`
	StartedAt          time.Time               `json:"startedAt"`
	FinishedAt         time.Time               `json:"finishedAt,omitzero"`
	ResolvedAt         time.Time               `json:"resolvedAt,omitzero"`
	Resolution         string                  `json:"resolution,omitempty"`
	Phase              string                  `json:"phase"`
	Code               string                  `json:"code,omitempty"`
	RepairCapability   string                  `json:"repairCapability,omitempty"`
	RepairSummary      cpaMonitorSummary       `json:"repairSummary"`
	ObservationSummary *cpaMonitorSummary      `json:"observationSummary,omitempty"`
	RepairsDone        bool                    `json:"repairsDone"`
	MaintenanceDone    bool                    `json:"maintenanceDone"`
	Children           []poolPipelineChild     `json:"children,omitempty"`
	Maintenance        poolPipelineMaintenance `json:"maintenance"`
	NeedsReview        bool                    `json:"needsReview"`
}

type poolPipelineDocument struct {
	SchemaVersion      int                  `json:"schemaVersion"`
	Revision           uint64               `json:"revision"`
	Next               map[string]time.Time `json:"next"`
	ReleasedOperations map[string]string    `json:"releasedOperations,omitempty"`
	Current            *poolPipelineCycle   `json:"current,omitempty"`
	Last               *poolPipelineCycle   `json:"last,omitempty"`
}

type poolPipelineChildStatus struct {
	ChildID              string `json:"childId"`
	JobID                string `json:"jobId"`
	Purpose              string `json:"purpose"`
	State                string `json:"state"`
	Settled              bool   `json:"settled"`
	PersistenceConfirmed bool   `json:"persistenceConfirmed"`
	NeedsReview          bool   `json:"needsReview"`
	LoginFailed          bool   `json:"loginFailed,omitempty"`
	SyncFailed           bool   `json:"syncFailed,omitempty"`
	Code                 string `json:"code,omitempty"`
}

type poolPipelineStatus struct {
	Revision               uint64                    `json:"revision"`
	Available              bool                      `json:"available"`
	Active                 bool                      `json:"active"`
	CycleID                string                    `json:"cycleId,omitempty"`
	Target                 string                    `json:"target,omitempty"`
	Phase                  string                    `json:"phase,omitempty"`
	State                  string                    `json:"state"`
	StartedAt              time.Time                 `json:"startedAt,omitzero"`
	FinishedAt             time.Time                 `json:"finishedAt,omitzero"`
	ResolvedAt             time.Time                 `json:"resolvedAt,omitzero"`
	ClosedWaiting          bool                      `json:"closedWaiting,omitempty"`
	NextInspectionAt       time.Time                 `json:"nextInspectionAt,omitzero"`
	RepairCapability       string                    `json:"repairCapability,omitempty"`
	RepairSummary          cpaMonitorSummary         `json:"repairSummary"`
	ObservationSummary     *cpaMonitorSummary        `json:"observationSummary,omitempty"`
	Children               []poolPipelineChildStatus `json:"children,omitempty"`
	MaintenanceOperationID string                    `json:"maintenanceOperationId,omitempty"`
	MaintenanceCode        string                    `json:"maintenanceCode,omitempty"`
	NeedsReview            bool                      `json:"needsReview"`
	SaveBlocked            bool                      `json:"saveBlocked"`
	Reason                 string                    `json:"reason,omitempty"`
}
