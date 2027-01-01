package session

// TmuxSessionName is the tmux session that holds a workspace's panes, for a
// reader outside this package that lists them.
func TmuxSessionName(workspace string) string { return tmuxSessionName(workspace) }
