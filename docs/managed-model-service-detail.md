# Managed model service deployment and verification

[Managed model service](managed-model-service.md)

## Provisioning

Build the separate binary with
`go build -o offload-model-service ./cmd/offload-model-service`. An administrator
installs it in a root-owned location where neither the caller nor the service
user can replace it. Run it as a dedicated local account through a system
service manager, using a root-owned launch configuration. Use a system
LaunchDaemon with `UserName` on macOS, or a systemd unit with `User=` on Linux.
Keep the launch environment under system administration. The broker has no
tool launcher or user-defined script configuration.

Give the service account a private directory for its key, and a separate
directory owned by the service account, searchable by the caller, for the
socket. Both paths need protected ancestors. On macOS use canonical paths,
for example `/private/var/…` when the usual path contains a symlink. Store the
official API key in a 0400 file owned by the service account. Use an
administrator-owned configuration file and pass its path with `-config`.
The service rejects symbolic links and insecure ownership or mode for
configuration and key files.

The configuration names the socket, caller OS UID and permitted accounts.
For example, a deployment that has provisioned the paths below can use:

```json
{
  "socket": "/private/var/offload-model/run/messages.sock",
  "caller_uid": 501,
  "accounts": {
    "operations-test": {
      "key_file": "/private/var/offload-model/keys/operations-test",
      "models": ["claude-sonnet-5-5"],
      "max_output_tokens": 8192,
      "requests_per_minute": 20
    }
  }
}
```

Use the actual caller UID and a model the account provides. The caller sets
the expected service UID separately. Stop the service and check for a live
listener before removing a stale socket after an abnormal exit. Restart the
service to pick up a key rotation.

## Runtime boundary

The Unix protocol carries one bounded Messages API request per connection.
Each direction verifies the peer UID before accepting the exchange. The
service limits concurrent requests and the allowed models, output tokens and
request rate per account. The only provider operation is an HTTPS Messages
request to Anthropic. The client transport uses system certificate
validation, does not use a proxy configured through environment variables,
and does not follow redirects. Provider failures return the HTTP status
without exposing a response body. There is no TCP listener.

`execution.ManagedModelPool` selects explicit account and model overrides
against enabled accounts, otherwise prefers an eligible default account and
rotates other eligible accounts. `RunTurn` keeps one selection through the
tool loop, returns the updated history, and rejects unlisted tool requests.
The caller provides the approved tools and their execution function.
`OpenManagedSession` keeps history and selection in a private directory per
conversation, and refuses to replay an interrupted turn. Callers managing
their own history supply it together with the original session selection. An operation which may have run requires a deliberate decision
before retrying. Existing native accounts keep their existing SDK entry points.

An OS user permitted to connect to the socket can also initiate calls through
another process running under that same UID, subject to the service's account,
model and rate policy. The service does not infer a specific Agent or tool
process from a UID. Keep this boundary in mind when approving any user which
runs tools or receives group messages. Separate caller authorization is
needed if use by other processes running as the same UID is prohibited.
Administrative access to the host remains trusted.

## Verification

Run `go test -race ./internal/managedmodel ./pkg/execution` for synthetic
endpoint, credential handling, peer checks, concurrency, account routing
and caller-side tool execution. The in-process IPC test is a protocol test
and uses the test user's UID. Before enabling real use, verify the
administrator-provisioned service on the deployment OS with a synthetic key:
verify the caller cannot read the private key path or service process
environment, wrong UIDs cannot invoke the socket, and results and logs
contain no key. Then provision the approved API key and verify one authorized
direct call before switching traffic.
