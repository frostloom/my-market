// Package a2a implements the shared internal Agent-to-Agent protocol subset:
// agent cards, signed caller context, JSON-RPC 2.0 task methods and schema
// validation.
package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// ProtocolVersion is the only agent card protocol version this package speaks.
const ProtocolVersion = "1.0"

type AgentCard struct {
	ProtocolVersion string       `json:"protocol_version"`
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	Description     string       `json:"description"`
	Version         string       `json:"version"`
	URL             string       `json:"url"`
	Capabilities    Capabilities `json:"capabilities"`
	Skills          []Skill      `json:"skills"`
}

type Capabilities struct {
	Streaming bool `json:"streaming"`
}

type Skill struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Description       string         `json:"description"`
	DisplayName       string         `json:"display_name"`
	RunningLabel      string         `json:"running_label"`
	InputSchema       map[string]any `json:"input_schema"`
	OutputSchema      map[string]any `json:"output_schema"`
	NeedsReasoning    bool           `json:"needs_reasoning"`
	CancelPolicy      string         `json:"cancel_policy"`
	ConfirmationLevel int            `json:"confirmation_level"`
	ReplacesLocalTool string         `json:"replaces_local_tool"`
}

type TaskState string

const (
	TaskSubmitted     TaskState = "submitted"
	TaskWorking       TaskState = "working"
	TaskInputRequired TaskState = "input-required"
	TaskCompleted     TaskState = "completed"
	TaskCanceled      TaskState = "canceled"
	TaskFailed        TaskState = "failed"
	TaskRejected      TaskState = "rejected"
)

type Task struct {
	ID            string     `json:"id"`
	ContextID     string     `json:"context_id"`
	AgentID       string     `json:"agent_id"`
	Skill         string     `json:"skill"`
	State         TaskState  `json:"state"`
	StatusMessage string     `json:"status_message"`
	Artifacts     []Artifact `json:"artifacts"`
	Error         *TaskError `json:"error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// TaskErrorCodeUserFacing marks a failed task whose StatusMessage is a safe,
// user-facing explanation produced by the subagent rather than an internal
// fault; the main agent may surface it to the model/user.
const TaskErrorCodeUserFacing = "user_facing"

type TaskError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type TaskMeta struct {
	SessionID      string `json:"session_id"`
	WorkspaceID    uint64 `json:"workspace_id"`
	ActorSubjectID string `json:"actor_subject_id"`
	Source         string `json:"source"`
}

type Artifact struct {
	Name     string          `json:"name"`
	MIMEType string          `json:"mime_type"`
	Data     json.RawMessage `json:"data"`
}

type Message struct {
	Role      string `json:"role"`
	Parts     []Part `json:"parts"`
	ContextID string `json:"context_id"`
	TaskID    string `json:"task_id"`
}

type Part struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
	Text string          `json:"text,omitempty"`
}

type SendMessageParams struct {
	AgentID string  `json:"agent_id"`
	Skill   string  `json:"skill"`
	Message Message `json:"message"`
}

type GetTaskParams struct {
	TaskID string `json:"task_id"`
}

type CancelTaskParams struct {
	TaskID string `json:"task_id"`
}

type CallerContext struct {
	SessionID   string   `json:"session_id"`
	SubjectID   string   `json:"subject_id"`
	WorkspaceID uint64   `json:"workspace_id"`
	Source      string   `json:"source"`
	Roles       []string `json:"roles"`
	TraceID     string   `json:"trace_id"`
	IssuedAt    int64    `json:"issued_at"`
	ExpiresAt   int64    `json:"expires_at"`
}

type SkillRequest struct {
	TaskID    string          `json:"task_id"`
	ContextID string          `json:"context_id"`
	AgentID   string          `json:"agent_id"`
	Skill     string          `json:"skill"`
	Input     json.RawMessage `json:"input"`
	Caller    CallerContext   `json:"caller"`
}

// ActionDecisionRequest asks a subagent that owns an action to advance its
// state machine. The main agent only forwards an opaque action_id and the
// card decision; it never replays domain parameters or confirmation tokens.
type ActionDecisionRequest struct {
	ActionID                 string `json:"action_id"`
	Decision                 string `json:"decision"`
	AcknowledgedIrreversible bool   `json:"acknowledged_irreversible,omitempty"`
	ConfirmationLevel        int    `json:"confirmation_level,omitempty"`
}

// ActionDecisionResult is the subagent's authoritative action state after a
// decision. StatusMessage is safe to show to the buyer when it is present.
type ActionDecisionResult struct {
	ActionID           string `json:"action_id"`
	State              string `json:"state"`
	StatusMessage      string `json:"status_message,omitempty"`
	ErrorCode          string `json:"error_code,omitempty"`
	Retryable          bool   `json:"retryable,omitempty"`
	CompensationStatus string `json:"compensation_status,omitempty"`
}

// ActionErrorCode values describe why a decision did not advance the action.
const (
	ActionErrorNotFound             = "not_found"
	ActionErrorExpired              = "expired"
	ActionErrorConfirmationRequired = "confirmation_required"
	ActionErrorInvalidState         = "invalid_state"
	ActionErrorCancelRejected       = "cancel_rejected"
	ActionErrorBuyerRequired        = "buyer_required"
)

// ActionHandler advances a subagent-owned action for actions/decide.
type ActionHandler func(context.Context, CallerContext, ActionDecisionRequest) (ActionDecisionResult, error)

type SkillResult struct {
	State         TaskState  `json:"state"`
	StatusMessage string     `json:"status_message"`
	Artifacts     []Artifact `json:"artifacts"`
	Error         *TaskError `json:"error"`
}

type SkillHandler func(context.Context, SkillRequest) (SkillResult, error)

type Event struct {
	Type           string          `json:"type"`
	SessionID      string          `json:"session_id"`
	TaskID         string          `json:"task_id"`
	ActionID       string          `json:"action_id"`
	AgentID        string          `json:"agent_id"`
	Skill          string          `json:"skill"`
	ActorSubjectID string          `json:"actor_subject_id"`
	WorkspaceID    uint64          `json:"workspace_id"`
	State          string          `json:"state"`
	Detail         json.RawMessage `json:"detail"`
	CreatedAt      time.Time       `json:"created_at"`
}

// JSON-RPC 2.0 error codes used by the internal protocol.
const (
	RPCInvalidRequest    = -32600
	RPCMethodNotFound    = -32601
	RPCInvalidParams     = -32602
	RPCInternalError     = -32603
	RPCUnauthorized      = -32001
	RPCTaskNotFound      = -32002
	RPCTaskNotCancelable = -32003
	RPCSkillFailed       = -32010
)

// RPCError is both the JSON-RPC error payload and the error returned by Client.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("a2a rpc error %d: %s", e.Code, e.Message)
}
