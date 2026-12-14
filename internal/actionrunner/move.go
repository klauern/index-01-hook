package actionrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Move identifies one explicit task move.
type Move struct {
	TaskID        string
	FromProjectID string
	ToProjectID   string
}

// MovePermission checks permission for one request and exact move.
type MovePermission interface {
	AuthorizeMove(context.Context, string, Move) error
}

// MovePort performs one provider-neutral task move.
type MovePort interface {
	MoveTask(context.Context, Move) error
}

// MoveHandler is an offline action handler. It is not registered by production code.
type MoveHandler struct {
	permission MovePermission
	port       MovePort
}

// NewMoveHandler creates a move handler with explicit permission and move ports.
func NewMoveHandler(permission MovePermission, port MovePort) (*MoveHandler, error) {
	if permission == nil || port == nil {
		return nil, errors.New("permission and move port are required")
	}
	return &MoveHandler{permission: permission, port: port}, nil
}

// Validate checks the target and strict move input before authorization or execution.
func (h *MoveHandler) Validate(_ context.Context, request Request) error {
	_, err := decodeMove(request)
	return err
}

// Authorize checks permission for the request ID and exact task move.
func (h *MoveHandler) Authorize(ctx context.Context, request Request) error {
	move, err := decodeMove(request)
	if err != nil {
		return err
	}
	if strings.TrimSpace(request.ID) == "" || request.ID != strings.TrimSpace(request.ID) {
		return errors.New("invalid request ID")
	}
	return h.permission.AuthorizeMove(ctx, request.ID, move)
}

// Execute sends the exact task move to the provider-neutral move port.
func (h *MoveHandler) Execute(ctx context.Context, request Request) error {
	move, err := decodeMove(request)
	if err != nil {
		return err
	}
	return h.port.MoveTask(ctx, move)
}

func decodeMove(request Request) (Move, error) {
	if request.Target == "" || strings.TrimSpace(request.Target) != request.Target {
		return Move{}, errors.New("target must be an exact task ID")
	}
	move := Move{TaskID: request.Target}
	decoder := json.NewDecoder(bytes.NewReader(request.Input))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return Move{}, errors.New("input must be a JSON object")
	}
	values := map[string]string{}
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return Move{}, err
		}
		key, ok := token.(string)
		if !ok || (key != "fromProjectId" && key != "toProjectId") {
			return Move{}, errors.New("unknown move field")
		}
		if _, exists := values[key]; exists {
			return Move{}, errors.New("duplicate move field")
		}
		var text string
		if err := decoder.Decode(&text); err != nil {
			return Move{}, errors.New("move field must be a string")
		}
		if text == "" || strings.TrimSpace(text) != text {
			return Move{}, errors.New("move field must be exact and nonblank")
		}
		values[key] = text
	}
	if _, err := decoder.Token(); err != nil {
		return Move{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Move{}, errors.New("trailing JSON data")
	}
	from, hasFrom := values["fromProjectId"]
	to, hasTo := values["toProjectId"]
	if !hasFrom || !hasTo {
		return Move{}, errors.New("both project IDs are required")
	}
	if from == to {
		return Move{}, errors.New("source and destination projects must differ")
	}
	move.FromProjectID, move.ToProjectID = from, to
	return move, nil
}
