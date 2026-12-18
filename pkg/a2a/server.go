package a2a

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	cardPathSuffix      = "/.well-known/agent-card.json"
	maxRequestBodyBytes = 1 << 20
	taskPersistTimeout  = 5 * time.Second
)

type Server struct {
	agentID       string
	card          AgentCard
	store         TaskStore
	internalToken string
	secret        []byte
	handlers      map[string]SkillHandler
	skills        map[string]Skill
	actionHandler ActionHandler
}

func NewServer(agentID string, card AgentCard, store TaskStore, internalToken string, secret []byte, handlers map[string]SkillHandler) (*Server, error) {
	if store == nil {
		return nil, errors.New("a2a: task store is required")
	}
	if len(handlers) == 0 {
		return nil, errors.New("a2a: at least one skill handler is required")
	}
	if card.ProtocolVersion == "" {
		card.ProtocolVersion = ProtocolVersion
	}
	if err := ValidateCard(card); err != nil {
		return nil, err
	}
	if card.ID != agentID {
		return nil, fmt.Errorf("a2a: agent card id %q does not match server agent id %q", card.ID, agentID)
	}
	skills := make(map[string]Skill, len(card.Skills))
	for _, skill := range card.Skills {
		skills[skill.ID] = skill
	}
	copiedHandlers := make(map[string]SkillHandler, len(handlers))
	for skillID, handler := range handlers {
		copiedHandlers[skillID] = handler
	}
	return &Server{
		agentID:       agentID,
		card:          card,
		store:         store,
		internalToken: internalToken,
		secret:        append([]byte(nil), secret...),
		handlers:      copiedHandlers,
		skills:        skills,
	}, nil
}

// SetActionHandler registers actions/decide for a subagent that owns pending
// actions. Call it before serving requests.
func (s *Server) SetActionHandler(handler ActionHandler) {
	s.actionHandler = handler
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, cardPathSuffix) {
			s.handleCard(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		s.handleRPC(w, r)
	})
}

func (s *Server) handleCard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte(`{"error":"method not allowed"}`))
		return
	}
	if !validControlToken(r.Header.Get(HeaderControlToken), s.internalToken) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	writeJSON(w, http.StatusOK, s.card)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if !validControlToken(r.Header.Get(HeaderControlToken), s.internalToken) {
		writeRPCError(w, nil, RPCUnauthorized, "unauthorized")
		return
	}
	caller, err := VerifyCallerContext(
		s.secret,
		r.Header.Get(HeaderCallerContext),
		r.Header.Get(HeaderCallerSignature),
		time.Now(),
	)
	if err != nil {
		writeRPCError(w, nil, RPCUnauthorized, "unauthorized")
		return
	}
	ctx := r.Context()
	if token, ok := bearerTokenFromHeader(r.Header.Get(HeaderBuyerAuthorization)); ok {
		ctx = WithBuyerToken(ctx, token)
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var request rpcRequest
	if err := decodeStrictJSONReader(r.Body, &request); err != nil {
		writeRPCError(w, nil, RPCInvalidRequest, "invalid request")
		return
	}
	if request.JSONRPC != "2.0" || request.Method == "" {
		writeRPCError(w, request.ID, RPCInvalidRequest, "invalid request")
		return
	}

	var (
		result any
		rpcErr *RPCError
	)
	switch request.Method {
	case "message/send":
		result, rpcErr = s.handleSendMessage(ctx, caller, request.Params)
	case "tasks/get":
		result, rpcErr = s.handleGetTask(ctx, caller, request.Params)
	case "tasks/cancel":
		result, rpcErr = s.handleCancelTask(ctx, caller, request.Params)
	case "actions/decide":
		result, rpcErr = s.handleActionDecision(ctx, caller, request.Params)
	default:
		rpcErr = &RPCError{Code: RPCMethodNotFound, Message: fmt.Sprintf("method %q not found", request.Method)}
	}
	if rpcErr != nil {
		writeRPCError(w, request.ID, rpcErr.Code, rpcErr.Message)
		return
	}
	id := request.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *Server) handleActionDecision(ctx context.Context, caller CallerContext, rawParams json.RawMessage) (any, *RPCError) {
	if s.actionHandler == nil {
		return nil, &RPCError{Code: RPCMethodNotFound, Message: "method \"actions/decide\" not found"}
	}
	var params ActionDecisionRequest
	if err := decodeParams(rawParams, &params); err != nil {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "invalid params: " + err.Error()}
	}
	params.ActionID = strings.TrimSpace(params.ActionID)
	params.Decision = strings.ToLower(strings.TrimSpace(params.Decision))
	if params.ActionID == "" || len(params.ActionID) > 64 {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "action_id is required"}
	}
	switch params.Decision {
	case "confirm", "cancel", "pause", "resume":
	default:
		return nil, &RPCError{Code: RPCInvalidParams, Message: "decision must be confirm, cancel, pause or resume"}
	}
	result, err := s.actionHandler(ctx, caller, params)
	if err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "action decision failed"}
	}
	return result, nil
}

func (s *Server) handleSendMessage(ctx context.Context, caller CallerContext, rawParams json.RawMessage) (any, *RPCError) {
	var params SendMessageParams
	if err := decodeParams(rawParams, &params); err != nil {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "invalid params: " + err.Error()}
	}
	skill, ok := s.skills[params.Skill]
	if !ok {
		return nil, &RPCError{Code: RPCInvalidParams, Message: fmt.Sprintf("unknown skill %q", params.Skill)}
	}
	handler, ok := s.handlers[params.Skill]
	if !ok || handler == nil {
		return nil, &RPCError{Code: RPCInvalidParams, Message: fmt.Sprintf("unknown skill %q", params.Skill)}
	}
	var data json.RawMessage
	foundData := false
	for _, part := range params.Message.Parts {
		if part.Type == "data" {
			data = part.Data
			foundData = true
			break
		}
	}
	if !foundData || len(bytes.TrimSpace(data)) == 0 {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "message requires a data part"}
	}
	if err := ValidateObject(skill.InputSchema, data); err != nil {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "invalid skill input: " + err.Error()}
	}

	taskID, err := newTaskID()
	if err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "generate task id: " + err.Error()}
	}
	now := time.Now().UTC()
	task := Task{
		ID:        taskID,
		ContextID: params.Message.ContextID,
		AgentID:   s.agentID,
		Skill:     params.Skill,
		State:     TaskSubmitted,
		CreatedAt: now,
		UpdatedAt: now,
	}
	meta := TaskMeta{
		SessionID:      caller.SessionID,
		WorkspaceID:    caller.WorkspaceID,
		ActorSubjectID: caller.SubjectID,
		Source:         caller.Source,
	}
	if err := s.store.SaveTask(ctx, task, meta); err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "save task: " + err.Error()}
	}
	createdDetail, err := json.Marshal(map[string]json.RawMessage{"input": data})
	if err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "encode task detail: " + err.Error()}
	}
	if err := s.store.AppendEvent(ctx, s.newEvent("task.created", task, meta, createdDetail)); err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "append event: " + err.Error()}
	}

	result, err := runSkillHandler(ctx, handler, SkillRequest{
		TaskID:    task.ID,
		ContextID: task.ContextID,
		AgentID:   s.agentID,
		Skill:     params.Skill,
		Input:     cloneRawJSON(data),
		Caller:    caller,
	})
	if err != nil {
		persistCtx, cancel := taskPersistenceContext(ctx)
		defer cancel()
		failed, failErr := s.failTask(persistCtx, task, meta, "skill_failed", err.Error())
		if failErr != nil {
			return nil, &RPCError{Code: RPCInternalError, Message: "save failed task: " + failErr.Error()}
		}
		return failed, nil
	}
	for _, artifact := range result.Artifacts {
		if artifactErr := ValidateObject(skill.OutputSchema, artifact.Data); artifactErr != nil {
			persistCtx, cancel := taskPersistenceContext(ctx)
			defer cancel()
			failed, failErr := s.failTask(persistCtx, task, meta, "invalid_output", fmt.Sprintf("artifact %q: %v", artifact.Name, artifactErr))
			if failErr != nil {
				return nil, &RPCError{Code: RPCInternalError, Message: "save failed task: " + failErr.Error()}
			}
			return failed, nil
		}
	}

	state := result.State
	if state == "" {
		if result.Error != nil {
			state = TaskFailed
		} else {
			state = TaskCompleted
		}
	}
	if !validTaskState(state) {
		persistCtx, cancel := taskPersistenceContext(ctx)
		defer cancel()
		failed, failErr := s.failTask(persistCtx, task, meta, "invalid_output", fmt.Sprintf("invalid task state %q", state))
		if failErr != nil {
			return nil, &RPCError{Code: RPCInternalError, Message: "save failed task: " + failErr.Error()}
		}
		return failed, nil
	}
	if state == TaskCompleted && len(result.Artifacts) == 0 {
		persistCtx, cancel := taskPersistenceContext(ctx)
		defer cancel()
		failed, failErr := s.failTask(persistCtx, task, meta, "invalid_output", "completed task requires at least one artifact")
		if failErr != nil {
			return nil, &RPCError{Code: RPCInternalError, Message: "save failed task: " + failErr.Error()}
		}
		return failed, nil
	}
	task.State = state
	task.StatusMessage = result.StatusMessage
	task.Artifacts = result.Artifacts
	task.Error = result.Error
	if task.State == TaskFailed && task.Error == nil {
		message := task.StatusMessage
		if message == "" {
			message = "skill failed"
		}
		task.Error = &TaskError{Code: "skill_failed", Message: message}
	}
	task.UpdatedAt = time.Now().UTC()
	persistCtx, cancel := taskPersistenceContext(ctx)
	defer cancel()
	if err := s.store.SaveTask(persistCtx, task, meta); err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "save task: " + err.Error()}
	}
	if err := s.recordOutcome(persistCtx, task, meta); err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "append event: " + err.Error()}
	}
	return task, nil
}

// runSkillHandler converts a handler panic into an error so the task still
// reaches a terminal failed state.
func runSkillHandler(ctx context.Context, handler SkillHandler, req SkillRequest) (result SkillResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("skill handler panic: %v", recovered)
		}
	}()
	return handler(ctx, req)
}

// taskPersistenceContext detaches terminal task writes from caller cancellation
// so a timed-out client still leaves a recorded failed/completed outcome.
func taskPersistenceContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), taskPersistTimeout)
}

func (s *Server) handleGetTask(ctx context.Context, caller CallerContext, rawParams json.RawMessage) (any, *RPCError) {
	var params GetTaskParams
	if err := decodeParams(rawParams, &params); err != nil {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "invalid params: " + err.Error()}
	}
	if strings.TrimSpace(params.TaskID) == "" {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "task_id is required"}
	}
	task, meta, err := s.store.GetTask(ctx, params.TaskID)
	if err != nil {
		if errors.Is(err, ErrTaskNotFound) {
			return nil, &RPCError{Code: RPCTaskNotFound, Message: "task not found"}
		}
		return nil, &RPCError{Code: RPCInternalError, Message: "load task: " + err.Error()}
	}
	if meta.SessionID != caller.SessionID || meta.WorkspaceID != caller.WorkspaceID {
		return nil, &RPCError{Code: RPCTaskNotFound, Message: "task not found"}
	}
	return task, nil
}

func (s *Server) handleCancelTask(ctx context.Context, caller CallerContext, rawParams json.RawMessage) (any, *RPCError) {
	var params CancelTaskParams
	if err := decodeParams(rawParams, &params); err != nil {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "invalid params: " + err.Error()}
	}
	if strings.TrimSpace(params.TaskID) == "" {
		return nil, &RPCError{Code: RPCInvalidParams, Message: "task_id is required"}
	}
	task, meta, err := s.store.GetTask(ctx, params.TaskID)
	if err != nil {
		if errors.Is(err, ErrTaskNotFound) {
			return nil, &RPCError{Code: RPCTaskNotFound, Message: "task not found"}
		}
		return nil, &RPCError{Code: RPCInternalError, Message: "load task: " + err.Error()}
	}
	if meta.SessionID != caller.SessionID || meta.WorkspaceID != caller.WorkspaceID {
		return nil, &RPCError{Code: RPCTaskNotFound, Message: "task not found"}
	}
	switch task.State {
	case TaskSubmitted, TaskWorking, TaskInputRequired:
	default:
		return nil, &RPCError{Code: RPCTaskNotCancelable, Message: "task is not cancelable"}
	}
	task.State = TaskCanceled
	task.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveTask(ctx, task, meta); err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "save task: " + err.Error()}
	}
	if err := s.store.AppendEvent(ctx, s.newEvent("task.canceled", task, meta, nil)); err != nil {
		return nil, &RPCError{Code: RPCInternalError, Message: "append event: " + err.Error()}
	}
	return task, nil
}

func (s *Server) failTask(ctx context.Context, task Task, meta TaskMeta, code, message string) (Task, error) {
	task.State = TaskFailed
	task.Error = &TaskError{Code: code, Message: message}
	task.Artifacts = nil
	task.UpdatedAt = time.Now().UTC()
	if err := s.store.SaveTask(ctx, task, meta); err != nil {
		return Task{}, err
	}
	detail, err := json.Marshal(task.Error)
	if err != nil {
		return Task{}, err
	}
	if err := s.store.AppendEvent(ctx, s.newEvent("task.failed", task, meta, detail)); err != nil {
		return Task{}, err
	}
	return task, nil
}

func (s *Server) recordOutcome(ctx context.Context, task Task, meta TaskMeta) error {
	eventType := "task.updated"
	switch task.State {
	case TaskCompleted:
		eventType = "task.completed"
	case TaskFailed:
		eventType = "task.failed"
	case TaskRejected:
		eventType = "task.rejected"
	case TaskCanceled:
		eventType = "task.canceled"
	case TaskInputRequired:
		eventType = "task.input_required"
	}
	var detail json.RawMessage
	if task.Error != nil {
		encoded, err := json.Marshal(task.Error)
		if err != nil {
			return err
		}
		detail = encoded
	}
	return s.store.AppendEvent(ctx, s.newEvent(eventType, task, meta, detail))
}

func (s *Server) newEvent(eventType string, task Task, meta TaskMeta, detail json.RawMessage) Event {
	return Event{
		Type:           eventType,
		SessionID:      meta.SessionID,
		TaskID:         task.ID,
		AgentID:        task.AgentID,
		Skill:          task.Skill,
		ActorSubjectID: meta.ActorSubjectID,
		WorkspaceID:    meta.WorkspaceID,
		State:          string(task.State),
		Detail:         detail,
		CreatedAt:      time.Now().UTC(),
	}
}

func validTaskState(state TaskState) bool {
	switch state {
	case TaskSubmitted, TaskWorking, TaskInputRequired, TaskCompleted, TaskCanceled, TaskFailed, TaskRejected:
		return true
	}
	return false
}

func decodeParams(raw json.RawMessage, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("params are required")
	}
	return decodeStrictJSON(raw, out)
}

func newTaskID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "task_" + hex.EncodeToString(buf), nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeRPCError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, http.StatusOK, rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &RPCError{Code: code, Message: message},
	})
}
