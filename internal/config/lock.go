package config

// OnLockWait is called when a change finds the config lock held, before it
// waits. It does nothing outside a test, which uses it to know that a command
// is waiting.
var OnLockWait = func() {}
