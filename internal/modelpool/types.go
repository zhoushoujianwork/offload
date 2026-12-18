// Package modelpool assembles the model sources Offload can run on and discovers
// the models each of them offers.
//
// A Provider is one deduplicated source: a third-party Claude gateway, a managed
// account home (Codex, Claude or Antigravity), or the local native session of a
// backend that an existing Profile already selects. Discover asks every eligible
// provider for its catalog through worker.DiscoverModels and folds the answers
// into one Catalog of Models. Nothing here guesses or hardcodes a model ID.
//
// Discovery is tiered. A catalog fetched recently and still matching the
// provider's credential fingerprint is reused without any account query. Past
// that age, or on refresh, the provider is queried live. When a live query fails
// for a transient reason, the previous catalog is kept and labelled stale; when
// it fails in a way that makes old choices unsafe (rejected credentials, a
// signed-out account), the provider reports unavailable and offers nothing.
//
// Exact IDs aggregate within one backend. Floating aliases stay attached to
// their provider, and a raw ID shared by several backends is never merged. The
// one exception is the Claude 5.5 gateway trio (opus, sonnet, haiku): the dotted
// and hyphenated spellings share one model keyed by the hyphenated ID, while each
// Offer keeps the ID its gateway published.
//
// JSON contract (snake_case, schema_version 1). No field carries a credential,
// a gateway URL, a private path or a credential fingerprint:
//
//	Catalog  {"schema_version":1,"models":[Model],"providers":[Provider]}
//	Model    {"id","name","raw_model_id","backend","providers","available"}
//	Provider {"id","name","backend","kind","profile_name","disabled","status","reason","checked_at"}
//	Offer    {"model_id","raw_model_id","provider":Provider}
package modelpool

import (
	"errors"
	"fmt"

	"github.com/zhoushoujianwork/offload/internal/config"
)

// SchemaVersion is Catalog.SchemaVersion.
const SchemaVersion = 1

// Provider kinds.
const (
	// KindGateway is a third-party Claude gateway reached with a stored token.
	KindGateway = "gateway"
	// KindAccount is a managed account home, bound or not bound to a profile.
	KindAccount = "account"
	// KindLocal is the native login of the local machine, included only when an
	// existing profile selects it.
	KindLocal = "local"
)

// Provider statuses.
const (
	// StatusPending is returned by Providers: eligible, not queried yet.
	StatusPending = "pending"
	// StatusOK means the catalog is current (live, or cached and still fresh).
	StatusOK = "ok"
	// StatusStale means a live query failed transiently and the previous
	// catalog is kept. Its models are still offered.
	StatusStale = "stale"
	// StatusUnavailable means the provider cannot be used: a persisted
	// unhealthy flag, a signed-out account, an invalid gateway, or a failed
	// query without a safe earlier catalog. It offers no models.
	StatusUnavailable = "unavailable"
	// StatusDisabled means a profile or account switch paused the provider. It
	// is never queried. Models from a still-valid cached catalog stay listed
	// but are not counted as available.
	StatusDisabled = "disabled"
)

// Errors returned by Discover and Catalog.Offers.
var (
	// ErrConfigPath reports a config path that is not absolute.
	ErrConfigPath = errors.New("config path must be absolute")
	// ErrConfigUnreadable reports a config whose global switch cannot be read.
	ErrConfigUnreadable = errors.New("config could not be read or is invalid")
	// ErrUnknownModel reports a model that no provider listed.
	ErrUnknownModel = errors.New("unknown model")
	// ErrAmbiguousModel reports an unqualified raw ID listed under several backends.
	ErrAmbiguousModel = errors.New("ambiguous model")
	// ErrModelUnavailable reports a known model that has no available provider now.
	ErrModelUnavailable = errors.New("model has no available provider")
)

// Provider is one deduplicated model source. The JSON form is the redacted
// summary. Profile keeps the stored credentials for the run layer and is never
// encoded or printed.
type Provider struct {
	// ID is stable and opaque: "gateway:<smallest member profile>",
	// "<backend>:account:<account>" or "<backend>:local". It never contains a
	// credential, a URL or a digest of either.
	ID string `json:"id"`
	// Name is the carried profile name for a gateway, the account name for an
	// account, and "local session" for a local source.
	Name        string `json:"name"`
	DisplayName string `json:"display_name,omitempty"`
	Backend     string `json:"backend"`
	Kind        string `json:"kind"`
	// ProfileName is the stored profile that old run references use. It is empty
	// for an account home that no profile binds.
	ProfileName string `json:"profile_name,omitempty"`
	// Disabled is true when a profile or account switch paused the provider.
	Disabled bool `json:"disabled"`
	// Status is one of the Status constants. Reason is a fixed, sanitized
	// sentence and is empty when Status is ok or pending.
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// CheckedAt is the RFC 3339 UTC time of the catalog in use, if any.
	CheckedAt string `json:"checked_at,omitempty"`
	// Profile is the stored profile to run on. For a synthesized account it is
	// a minimal profile bound to that account. When duplicate profiles share one
	// source, the enabled one (then the smallest name) is carried.
	Profile config.Profile `json:"-"`
}

// String and GoString keep credentials out of logs and test output.
func (p Provider) String() string   { return fmt.Sprintf("provider %s (%s)", p.ID, p.Status) }
func (p Provider) GoString() string { return p.String() }

// available reports whether a run may use the provider's catalog right now.
func (p Provider) available() bool {
	return !p.Disabled && (p.Status == StatusOK || p.Status == StatusStale)
}

// Model is one model, aggregated over the providers of one backend.
type Model struct {
	// ID qualifies RawModelID by backend, and floating aliases by provider.
	ID string `json:"id"`
	// Name is the first provider display name in provider order, else the raw ID.
	Name string `json:"name"`
	// RawModelID is what the provider published and the worker needs. A merged
	// Claude 5.5 model carries the hyphenated spelling; Offer.RawModelID is the
	// ID to send to that offer's gateway.
	RawModelID string `json:"raw_model_id"`
	Backend    string `json:"backend"`
	// LegacyAlias is the previous unqualified spelling of an aggregated model.
	LegacyAlias string `json:"legacy_alias,omitempty"`
	// Providers counts enabled providers that have selected the model and still list it.
	Providers int `json:"providers"`
	// Available counts those that can run it now (enabled, status ok or stale).
	Available int `json:"available"`
}

// Offer is one way to run a model.
type Offer struct {
	ModelID    string   `json:"model_id"`
	RawModelID string   `json:"raw_model_id"`
	Provider   Provider `json:"provider"`
}

// Catalog is the result of Discover. Models and Providers are sorted: models by
// backend then raw ID, providers by ID.
type Catalog struct {
	SchemaVersion int        `json:"schema_version"`
	Models        []Model    `json:"models"`
	Providers     []Provider `json:"providers"`

	// offers holds the runnable offers by model key. Only a Catalog returned by
	// Discover can answer Offers; a decoded copy cannot.
	offers   map[string][]Offer
	selected map[string]bool
}
