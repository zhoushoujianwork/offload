# Managed model service

Managed model turns use an operator-authorized Anthropic API account. An
Offload SDK caller picks the model or uses the configured default, and the
service sends the request directly to Anthropic. The service keeps the key
under its own OS identity. Tools run in the SDK caller's process.

Personal Claude Code sessions use the normal native sign-in. Enabling a
managed account requires a separate service setup and an explicit caller
integration. The SDK addition leaves existing native profiles in place.

[Deployment and verification](managed-model-service-detail.md)
