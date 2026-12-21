package execution

import (
	"context"
	"encoding/json"

	"github.com/zhoushoujianwork/offload/internal/managedmodel"
)

// ManagedModelClient calls the dedicated local model service. The caller
// owns conversation state and executes any tools returned in model replies.
type ManagedModelClient struct {
	Socket     string
	ServiceUID uint32
}

// Message sends an Anthropic Messages API request using the selected account
// reference. The account must permit the requested model.
func (c ManagedModelClient) Message(ctx context.Context, account string, message json.RawMessage) (json.RawMessage, error) {
	return managedmodel.Call(ctx, c.Socket, c.ServiceUID, managedmodel.Request{
		Account: account,
		Message: message,
	})
}
