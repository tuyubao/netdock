package configapply

import (
	"errors"
	"time"
)

type State string

const (
	StateValidating     State = "VALIDATING"
	StatePlanning       State = "PLANNING"
	StateApplyingHot    State = "APPLYING_HOT"
	StateWritingConfig  State = "WRITING_CONFIG"
	StateRestarting     State = "RESTARTING"
	StateHealthChecking State = "HEALTH_CHECKING"
	StateVerifying      State = "VERIFYING"
	StateSucceeded      State = "SUCCEEDED"
	StateFailed         State = "FAILED"
)

var ErrApplyInProgress = errors.New("configuration apply already in progress")

type Request struct {
	NodeID                string
	Editable              []byte
	ExpectedDesiredSHA256 string
	ExpectedAppliedSHA256 string
	ActorID               string
	Source                string
}

type Operation struct {
	ID              string
	NodeID          string
	State           State
	Source          string
	DesiredSHA256   string
	AppliedSHA256   string
	CandidateSHA256 string
	Generation      int64
	ErrorCode       string
	ErrorMessage    string
	CreatedAtMs     int64
	UpdatedAtMs     int64
	FinishedAtMs    *int64
}

func (s State) terminal() bool { return s == StateSucceeded || s == StateFailed }

var now = func() time.Time { return time.Now().UTC() }
