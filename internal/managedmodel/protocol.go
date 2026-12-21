// Package managedmodel implements Offload's local Messages API transport.
package managedmodel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"time"
)

const (
	maxRequest  = 4 << 20
	maxResponse = 8 << 20
	callTimeout = 90 * time.Second
)

type Request struct {
	Account string          `json:"account"`
	Message json.RawMessage `json:"message"`
}

type response struct {
	Message json.RawMessage `json:"message,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// Call sends one Messages API operation and authenticates the service's OS
// identity before sending any model input. The socket never carries API keys.
func Call(ctx context.Context, socket string, serviceUID uint32, request Request) (json.RawMessage, error) {
	if serviceUID == 0 {
		return nil, errors.New("a dedicated model service UID is required")
	}
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > maxRequest {
		return nil, errors.New("invalid or oversized model request")
	}
	if !filepath.IsAbs(socket) {
		return nil, errors.New("an absolute model service socket path is required")
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, errors.New("model service unavailable")
	}
	defer conn.Close()
	uid, err := peerUID(conn.(*net.UnixConn))
	if err != nil || uid != serviceUID {
		return nil, errors.New("model service identity mismatch")
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, errors.New("could not set model service deadline")
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := conn.Write(payload); err != nil || conn.(*net.UnixConn).CloseWrite() != nil {
		return nil, errors.New("could not send model service request")
	}
	var reply response
	if err := decodeBounded(conn, maxResponse, &reply); err != nil {
		return nil, errors.New("invalid model service response")
	}
	if reply.Error != "" {
		return nil, errors.New(reply.Error)
	}
	if len(reply.Message) == 0 {
		return nil, errors.New("empty model service response")
	}
	return reply.Message, nil
}

func decodeBounded(r io.Reader, max int64, dest any) error {
	limited := &io.LimitedReader{R: r, N: max + 1}
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil {
		return err
	}
	var trailing json.RawMessage
	if dec.Decode(&trailing) != io.EOF || limited.N == 0 {
		return errors.New("unexpected data or oversized message")
	}
	return nil
}
