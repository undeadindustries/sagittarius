// Package winpty runs a child process attached to a Windows pseudoconsole
// (ConPTY, Windows 10 1809+). It exists because creack/pty has no Windows
// backend, yet the shell tool and the `sagittarius proxy` ToolHost both need a
// terminal so interactive programs (prompts, progress bars, colour) behave
// the same as they do under a Unix PTY.
//
// Every child is placed in a Job Object with KILL_ON_JOB_CLOSE, which is the
// Windows stand-in for a POSIX process group: KillTree terminates the whole
// descendant tree, and closing the Process kills anything still running, the
// way a hangup on a closed PTY master does on Unix.
//
// The pure helpers (environment block and command line construction) build on
// every OS so their tests run in the normal darwin/linux suite.
package winpty
