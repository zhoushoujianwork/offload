package execution

import "github.com/zhoushoujianwork/offload/internal/worker"

// NativeControls selects capabilities required by an embedding Host. Nil keeps
// existing delegated-task behavior. Unsupported backends fail before dispatch.
// CallerContext prevents Offload from adding its delegation role or discovering
// project instructions: the caller supplies the complete authorized context.
type NativeControls struct {
	Executable, ProfileDirectory, FreshSessionID, ForkFromSessionID string
	PermissionMode, JSONSchema, SkillDirectory                      string
	CallerContext, Extraction, RestrictedReadOnly                   bool
	CodexAppServer                                                  bool
	// NativeProject enables native instruction and Skill discovery in the selected workspace.
	NativeProject bool
	// PreToolUseBashHook is a caller-owned command run before Bash in a Claude NativeProject turn.
	PreToolUseBashHook *BashPreToolUseHook
	// SharedWorkspace permits a private caller-owned cwd outside the native state directory.
	SharedWorkspace bool
	// HostEnvironment inherits the host process's user environment while keeping
	// Claude and Codex state under EnvironmentDirectory.
	HostEnvironment bool
	// ClaudeUserHome uses the current OS user's default Claude login for the
	// child process while keeping the SDK working directory and state isolated.
	ClaudeUserHome    bool
	StreamEnvironment map[string]string
	// SkillRoots mounts and selects exact directories that each contain their own
	// regular SKILL.md. Descendant directories are not implicitly selected.
	SkillRoots   []string
	AllowedTools []string
	MCPServers   []MCPServer
	Images       []Image
}

// BashPreToolUseHook receives the Claude hook event as JSON on stdin. Exit 0
// with empty output or {} continues normal permission checks. Exit 2 or a
// PreToolUse JSON deny decision blocks Bash. Other failures block Bash too.
type BashPreToolUseHook struct {
	Command string // absolute executable path
	Args    []string
}

type MCPServer struct {
	Name, Command string
	Args          []string
}

type Image struct {
	Name, MediaType string
	Data            []byte
}

func nativeSnapshot(n *NativeControls) *worker.NativeControls {
	if n == nil {
		return nil
	}
	out := &worker.NativeControls{Executable: n.Executable, ProfileDirectory: n.ProfileDirectory,
		FreshSessionID: n.FreshSessionID, ForkFromSessionID: n.ForkFromSessionID,
		PermissionMode: n.PermissionMode, JSONSchema: n.JSONSchema, SkillDirectory: n.SkillDirectory,
		CallerContext: n.CallerContext, Extraction: n.Extraction, RestrictedReadOnly: n.RestrictedReadOnly,
		CodexAppServer: n.CodexAppServer, NativeProject: n.NativeProject, SharedWorkspace: n.SharedWorkspace, HostEnvironment: n.HostEnvironment, ClaudeUserHome: n.ClaudeUserHome, SkillRoots: append([]string(nil), n.SkillRoots...),
		AllowedTools: append([]string(nil), n.AllowedTools...)}
	if hook := n.PreToolUseBashHook; hook != nil {
		out.PreToolUseBashHook = &worker.BashPreToolUseHook{
			Command: hook.Command, Args: append([]string(nil), hook.Args...),
		}
	}
	out.StreamEnvironment = make(map[string]string, len(n.StreamEnvironment))
	for k, v := range n.StreamEnvironment {
		out.StreamEnvironment[k] = v
	}
	for _, s := range n.MCPServers {
		out.MCPServers = append(out.MCPServers, worker.NativeMCPServer{Name: s.Name, Command: s.Command, Args: append([]string(nil), s.Args...)})
	}
	for _, image := range n.Images {
		out.Images = append(out.Images, worker.NativeImage{Name: image.Name, MediaType: image.MediaType, Data: append([]byte(nil), image.Data...)})
	}
	return out
}
