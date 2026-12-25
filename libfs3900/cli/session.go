// Package cli drives the FS S3900 command line over an interactive SSH shell.
package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

// Config describes how to reach and authenticate to the switch.
type Config struct {
	Host          string
	Port          int
	Username      string
	Password      string
	PrivateKeyPEM []byte
	UseAgent      bool
	// AgentIdentity, if set, is a public key in authorized_keys format; only
	// that key is requested from the agent. Without it every agent key is
	// offered in turn, and an agent holding many keys runs into the
	// server's limit on authentication attempts.
	AgentIdentity  string
	EnablePassword string

	// Host key verification, in order of precedence.
	InsecureIgnoreHostKey bool
	// StrictErrors makes any output from a config-mode command a failure.
	// Every config command observed on the switch is silent on success.
	StrictErrors   bool
	HostKey        string // one public key in authorized_keys format
	KnownHostsFile string // default ~/.ssh/known_hosts

	Timeout time.Duration // per command; default 30s

	// Logf receives a line per command sent and per response received,
	// with secrets redacted.
	Logf func(format string, args ...any)
}

// Client is a serialised CLI session. It connects lazily and is safe for
// concurrent use; callers queue behind a mutex because the switch offers few
// vty lines and its CLI is modal.
type Client struct {
	cfg Config

	mu       sync.Mutex
	conn     *ssh.Client
	peer     string // IP address the session is connected to
	sess     *ssh.Session
	stdin    io.WriteCloser
	rx       chan []byte
	buf      []byte
	asked    string // confirmation question seen during the current command
	confirm  bool   // whether the current command may be confirmed
	promptRE *regexp.Regexp
	lastUsed time.Time
	width    int // column at which the switch wraps output
	rc       *RunningConfig
	// tried lists what was offered to the switch in the current login.
	tried []string
}

func New(cfg Config) *Client {
	if cfg.Port == 0 {
		cfg.Port = 22
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	if logf := cfg.Logf; logf == nil {
		cfg.Logf = func(string, ...any) {}
	} else {
		cfg.Logf = func(format string, args ...any) {
			logf("%s", Redact(fmt.Sprintf(format, args...)))
		}
	}
	return &Client{cfg: cfg}
}

const (
	defaultWidth = 80
	maxWidth     = 300 // upper limit of `terminal width`
)

// unwrap rejoins lines the switch broke at the terminal width. A line of
// exactly that many characters is taken to continue on the next line.
func unwrap(text string, width int) string {
	if width <= 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	out := lines[:0]
	for i := 0; i < len(lines); i++ {
		piece := strings.TrimRight(lines[i], "\r")
		l := piece
		for len(piece) == width && i+1 < len(lines) {
			i++
			piece = strings.TrimRight(lines[i], "\r")
			l += piece
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// CommandError is returned when the switch rejects a command. Its message is
// redacted; Command and Output are not.
type CommandError struct {
	Command string
	Output  string
}

func (e *CommandError) Error() string {
	return Redact(fmt.Sprintf("switch rejected %q: %s", e.Command, strings.TrimSpace(e.Output)))
}

var (
	ansiRE         = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	pagerRE        = regexp.MustCompile(`(?i)^\s*-+ ?more ?-+`)
	genericPrompt  = regexp.MustCompile(`^(\S.{0,62}?)(\([^)]*\))?([>#]) ?$`)
	questionSuffix = regexp.MustCompile(`[:?\]]\s*$`)
	// errorRE matches output that means a config command was not accepted.
	errorRE = regexp.MustCompile(`(?im)^\s*%|\b(invalid|error|fail(ed|ure|s)?|incomplete|ambiguous|unrecognized|illegal|denied|not exist|does not exist|not allowed|out of range|cannot|mismatch|unable|warining|warning)\b`)
)

// ---------------------------------------------------------------- public API

// RunningConfig returns the parsed running-config, fetching it on first use
// and after any write.
func (c *Client) RunningConfig(ctx context.Context) (*RunningConfig, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rc != nil {
		return c.rc, nil
	}
	if err := c.ready(ctx); err != nil {
		return nil, err
	}
	out, _, err := c.run(ctx, "show running-config", 3*c.cfg.Timeout)
	if err != nil {
		return nil, c.fail(err)
	}
	if strings.HasPrefix(strings.TrimSpace(out), "%") || !strings.Contains(out, "!") {
		return nil, &CommandError{Command: "show running-config", Output: out}
	}
	c.rc = ParseRunningConfig(unwrap(out, c.width))
	return c.rc, nil
}

// Exec runs one exec-mode command (typically `show ...`) and returns its output.
func (c *Client) Exec(ctx context.Context, cmd string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ready(ctx); err != nil {
		return "", err
	}
	out, _, err := c.run(ctx, cmd, c.cfg.Timeout)
	if err != nil {
		return "", c.fail(err)
	}
	return out, nil
}

// Configure enters global config mode, then the given sub-contexts (for
// example "interface ethernet 1/5"), runs cmds, and returns to exec mode. It
// stops at the first rejected command.
func (c *Client) Configure(ctx context.Context, contexts []string, cmds []string) error {
	if len(cmds) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ready(ctx); err != nil {
		return err
	}
	c.rc = nil

	all := append([]string{"configure terminal"}, contexts...)
	all = append(all, cmds...)

	var cmdErr error
	for _, cmd := range all {
		out, _, err := c.run(ctx, cmd, c.cfg.Timeout)
		if err != nil {
			return c.fail(err)
		}
		if errorRE.MatchString(out) || (c.cfg.StrictErrors && strings.TrimSpace(out) != "") {
			cmdErr = &CommandError{Command: cmd, Output: out}
			break
		}
		if strings.TrimSpace(out) != "" {
			c.cfg.Logf("unexpected output from %q: %s", cmd, strings.TrimSpace(out))
		}
	}

	if err := c.leaveConfig(ctx); err != nil {
		return c.fail(errors.Join(cmdErr, err))
	}
	return cmdErr
}

// ConfigureDropping runs one global config command that makes the switch
// close the session (seen with every change to `management telnet-client`,
// which ends the SSH session although the command is applied). A dropped
// connection is therefore not an error here; dropped reports whether it
// happened. The next call reconnects.
func (c *Client) ConfigureDropping(ctx context.Context, cmd string) (dropped bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ready(ctx); err != nil {
		return false, err
	}
	c.rc = nil
	if _, _, err := c.run(ctx, "configure terminal", c.cfg.Timeout); err != nil {
		return false, c.fail(err)
	}
	out, _, err := c.run(ctx, cmd, c.cfg.Timeout)
	if err != nil {
		c.cfg.Logf("session ended during %q (expected for this command): %v", cmd, err)
		c.disconnect()
		// Logins in quick succession are refused; give the switch a moment.
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-time.After(3 * time.Second):
		}
		return true, nil
	}
	var cmdErr error
	if errorRE.MatchString(out) || (c.cfg.StrictErrors && strings.TrimSpace(out) != "") {
		cmdErr = &CommandError{Command: cmd, Output: out}
	}
	if err := c.leaveConfig(ctx); err != nil {
		return false, c.fail(errors.Join(cmdErr, err))
	}
	return false, cmdErr
}

// Username returns the account the session logs in as.
func (c *Client) Username() string { return c.cfg.Username }

var (
	activeConfigRE = regexp.MustCompile(`(?m)^\s*(\S+)\s+Config\s+Active\b`)
	fileNameRE     = regexp.MustCompile(`(?i)file name`)
)

// ActiveConfigFile returns the name of the startup configuration file the
// switch boots from, as marked "Active" in `dir`.
func (c *Client) ActiveConfigFile(ctx context.Context) (string, error) {
	out, err := c.Exec(ctx, "dir")
	if err != nil {
		return "", err
	}
	m := activeConfigRE.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("fs3900 %s: `dir` lists no active config file", c.cfg.Host)
	}
	return m[1], nil
}

// SaveConfig runs `copy running-config startup-config`. The switch asks for
// the destination file name and offers no default; fileName answers that. If
// fileName is empty the active config file is used.
func (c *Client) SaveConfig(ctx context.Context, fileName string) error {
	if fileName == "" {
		var err error
		if fileName, err = c.ActiveConfigFile(ctx); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ready(ctx); err != nil {
		return err
	}
	const cmd = "copy running-config startup-config"
	timeout := 4 * c.cfg.Timeout
	c.buf = nil
	c.cfg.Logf(">> %s", cmd)
	if err := c.send(cmd + "\r"); err != nil {
		return c.fail(err)
	}
	line, err := c.readUntil(ctx, timeout, func(last string) bool {
		return c.promptRE.MatchString(last) || questionSuffix.MatchString(last)
	})
	if err != nil {
		return c.fail(err)
	}
	if !c.promptRE.MatchString(line) {
		if !fileNameRE.MatchString(line) {
			// Never guess the answer to a question we do not know.
			return c.fail(fmt.Errorf("%q asked an unexpected question: %q", cmd, line))
		}
		c.cfg.Logf("answering %q with %q", line, fileName)
		c.buf = append(c.buf, '\n')
		if err := c.send(fileName + "\r"); err != nil {
			return c.fail(err)
		}
		if line, err = c.readUntil(ctx, timeout, func(last string) bool {
			return c.promptRE.MatchString(last) || questionSuffix.MatchString(last)
		}); err != nil {
			return c.fail(err)
		}
		if !c.promptRE.MatchString(line) {
			return c.fail(fmt.Errorf("%q asked an unexpected question: %q", cmd, line))
		}
	}
	out := c.takeOutput(cmd)
	c.cfg.Logf("<< %s", out)
	c.lastUsed = time.Now()
	if errorRE.MatchString(out) {
		return &CommandError{Command: cmd, Output: out}
	}
	return nil
}

// Close ends the SSH session.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stdin != nil {
		_, _ = c.stdin.Write([]byte("exit\r"))
	}
	c.disconnect()
}

// ------------------------------------------------------------------ session

func (c *Client) fail(err error) error {
	// After an I/O level failure the session state is unknown; reconnect
	// next time rather than typing into the wrong mode.
	c.disconnect()
	return fmt.Errorf("fs3900 %s: %w", c.cfg.Host, err)
}

func (c *Client) disconnect() {
	if c.sess != nil {
		_ = c.sess.Close()
	}
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn, c.sess, c.stdin, c.rx, c.buf, c.rc = nil, nil, nil, nil, nil, nil
}

// ready makes sure there is a live session sitting at the exec prompt.
func (c *Client) ready(ctx context.Context) error {
	if c.conn != nil && time.Since(c.lastUsed) > time.Minute {
		// The switch drops idle sessions; check before trusting it.
		if _, _, err := c.run(ctx, "", 5*time.Second); err != nil {
			c.cfg.Logf("idle session is dead (%v), reconnecting", err)
			c.disconnect()
		}
	}
	if c.conn != nil {
		return nil
	}
	if err := c.connect(ctx); err != nil {
		c.disconnect()
		return fmt.Errorf("fs3900 %s: %w", c.cfg.Host, err)
	}
	return nil
}

func (c *Client) connect(ctx context.Context) error {
	addr := net.JoinHostPort(c.cfg.Host, strconv.Itoa(c.cfg.Port))
	d := net.Dialer{Timeout: c.cfg.Timeout}
	tcp, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	if host, _, err := net.SplitHostPort(tcp.RemoteAddr().String()); err == nil {
		c.peer = host
	}

	sshCfg := &ssh.ClientConfig{User: c.cfg.Username, Timeout: c.cfg.Timeout}
	if err := c.hostKeyPolicy(sshCfg, addr, tcp.RemoteAddr()); err != nil {
		tcp.Close()
		return err
	}
	closeAgent, err := c.authMethods(sshCfg)
	if err != nil {
		tcp.Close()
		return err
	}
	defer closeAgent()

	_ = tcp.SetDeadline(time.Now().Add(c.cfg.Timeout))
	cc, chans, reqs, err := ssh.NewClientConn(tcp, addr, sshCfg)
	if err != nil {
		tcp.Close()
		if len(c.tried) > 0 {
			return fmt.Errorf("login as %q failed; offered %s: %w", c.cfg.Username, strings.Join(c.tried, ", "), err)
		}
		return fmt.Errorf("ssh handshake: %w", err)
	}
	_ = tcp.SetDeadline(time.Time{})
	c.conn = ssh.NewClient(cc, chans, reqs)

	sess, err := c.conn.NewSession()
	if err != nil {
		return err
	}
	c.sess = sess
	// A wide terminal keeps the switch from wrapping echoed commands.
	if err := sess.RequestPty("vt100", 0, 511, ssh.TerminalModes{}); err != nil {
		return fmt.Errorf("request pty: %w", err)
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		return err
	}
	if c.stdin, err = sess.StdinPipe(); err != nil {
		return err
	}
	if err := sess.Shell(); err != nil {
		return fmt.Errorf("start shell: %w", err)
	}

	rx := make(chan []byte, 64)
	c.rx, c.buf = rx, nil
	go func() {
		defer close(rx)
		for {
			b := make([]byte, 4096)
			n, err := stdout.Read(b)
			if n > 0 {
				rx <- b[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	c.lastUsed = time.Now()
	return c.login(ctx)
}

// Invalidate drops the cached running-config, so that the next read asks
// the switch again. Writes do this themselves; it is for settings the switch
// only shows a moment after accepting them.
func (c *Client) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rc = nil
}

// PeerIP returns the IP address of the switch that this session reaches it
// by, connecting first if need be. Whatever carries that address must not be
// taken away.
func (c *Client) PeerIP(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.ready(ctx); err != nil {
		return "", err
	}
	return c.peer, nil
}

// Some commands make the switch ask before acting, e.g. leaving MSTP mode:
// "The configurations specific for MSTP mode will be lost. Continue <y/n>?".
// Left unanswered that hangs the session, so every such question is
// answered: yes for the commands listed here, whose loss the caller has
// asked for by sending them, and no for anything else, which then fails
// with the question as its output.
var (
	confirmRE     = regexp.MustCompile(`<y/n>\?\s*$`)
	confirmableRE = regexp.MustCompile(`^spanning-tree mode (stp|rstp)$`)
)

var hostnameCmdRE = regexp.MustCompile(`^(no )?hostname( |$)`)

// promptFor matches the prompt of a switch with the given name in any mode;
// the first group is the mode, e.g. "(config-if)".
func promptFor(base string) *regexp.Regexp {
	return regexp.MustCompile(`^` + regexp.QuoteMeta(base) + `(\([^)]*\))?[>#] ?$`)
}

// login waits for the first prompt, learns the hostname from it, escalates
// with `enable` if needed and turns the pager off.
func (c *Client) login(ctx context.Context) error {
	c.promptRE = genericPrompt
	line, err := c.readUntil(ctx, c.cfg.Timeout, genericPrompt.MatchString)
	if err != nil {
		return fmt.Errorf("waiting for login prompt: %w", err)
	}
	m := genericPrompt.FindStringSubmatch(line)
	base, privileged := m[1], m[3] == "#"
	c.promptRE = promptFor(base)
	c.buf = nil
	c.cfg.Logf("connected, prompt %q", line)

	if !privileged {
		if err := c.send("enable\r"); err != nil {
			return err
		}
		line, err := c.readUntil(ctx, c.cfg.Timeout, func(last string) bool {
			return c.promptRE.MatchString(last) || strings.HasPrefix(strings.ToLower(last), "password")
		})
		if err != nil {
			return fmt.Errorf("enable: %w", err)
		}
		if !c.promptRE.MatchString(line) {
			c.buf = nil
			if err := c.send(c.cfg.EnablePassword + "\r"); err != nil {
				return err
			}
			if line, err = c.readUntil(ctx, c.cfg.Timeout, c.promptRE.MatchString); err != nil {
				return fmt.Errorf("enable: %w", err)
			}
		}
		c.buf = nil
		if !strings.HasSuffix(strings.TrimSpace(line), "#") {
			return errors.New("could not reach privileged exec mode; check enable_password")
		}
	}

	// Best effort: if this firmware lacks the command, run() answers the
	// pager instead.
	if _, _, err := c.run(ctx, "terminal length 0", c.cfg.Timeout); err != nil {
		return err
	}
	// The switch hard-wraps output at its own idea of the terminal width
	// (80 by default) and ignores the width of the SSH pty. A wrapped
	// `switchport trunk allowed vlan add ...` line would parse as a shorter
	// list, so ask for the maximum and undo any wrapping that remains.
	c.width = defaultWidth
	out, _, err := c.run(ctx, fmt.Sprintf("terminal width %d", maxWidth), c.cfg.Timeout)
	if err != nil {
		return err
	}
	if !errorRE.MatchString(out) {
		c.width = maxWidth
	}
	return nil
}

func (c *Client) leaveConfig(ctx context.Context) error {
	_, mode, err := c.run(ctx, "end", c.cfg.Timeout)
	for i := 0; err == nil && mode != "" && i < 5; i++ {
		_, mode, err = c.run(ctx, "exit", c.cfg.Timeout)
	}
	if err != nil {
		return err
	}
	if mode != "" {
		return fmt.Errorf("could not leave config mode (still in %s)", mode)
	}
	return nil
}

// run sends one command and returns its output (echo and prompt removed) and
// the mode shown in the prompt that followed: "" for exec, otherwise e.g.
// "(config-if)".
func (c *Client) run(ctx context.Context, cmd string, timeout time.Duration) (string, string, error) {
	c.buf = nil
	c.asked, c.confirm = "", confirmableRE.MatchString(cmd)
	if cmd != "" {
		c.cfg.Logf(">> %s", cmd)
	}
	if err := c.send(cmd + "\r"); err != nil {
		return "", "", err
	}
	var mode string
	if hostnameCmdRE.MatchString(cmd) {
		// `hostname` changes the prompt, which is all we recognise the
		// end of output by. Accept any prompt once, then learn the new
		// name from it.
		c.promptRE = genericPrompt
		line, err := c.readUntil(ctx, timeout, genericPrompt.MatchString)
		if err != nil {
			return "", "", fmt.Errorf("%q: %w", Redact(cmd), err)
		}
		m := genericPrompt.FindStringSubmatch(line)
		c.promptRE = promptFor(m[1])
		mode = m[2]
		c.cfg.Logf("prompt is now %q", line)
	} else {
		line, err := c.readUntil(ctx, timeout, c.promptRE.MatchString)
		if err != nil {
			return "", "", fmt.Errorf("%q: %w", Redact(cmd), err)
		}
		mode = c.promptRE.FindStringSubmatch(line)[1]
	}
	out := c.takeOutput(cmd)
	if c.asked != "" && c.confirm {
		// The question and the echoed answer are not a complaint.
		out = ""
	}
	if cmd != "" && strings.TrimSpace(out) != "" && !strings.HasPrefix(cmd, "show ") {
		c.cfg.Logf("<< %s", out)
	}
	c.lastUsed = time.Now()
	return out, mode, nil
}

func (c *Client) send(s string) error {
	if c.stdin == nil {
		return errors.New("not connected")
	}
	_, err := c.stdin.Write([]byte(s))
	return err
}

// readUntil reads until done() accepts the last (possibly partial) line of
// the cleaned buffer and the stream has been quiet for a moment. Pager
// prompts are answered along the way. It returns that last line.
func (c *Client) readUntil(ctx context.Context, timeout time.Duration, done func(last string) bool) (string, error) {
	// Before the hostname is known any line ending in # or > looks like a
	// prompt, so wait longer for a login banner to finish.
	settle := 50 * time.Millisecond
	if c.promptRE == genericPrompt {
		settle = 300 * time.Millisecond
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	quiet := time.NewTimer(settle)
	defer quiet.Stop()

	for {
		select {
		case b, ok := <-c.rx:
			if !ok {
				return "", io.ErrUnexpectedEOF
			}
			c.buf = append(c.buf, b...)
			if pagerRE.MatchString(lastLine(c.buf)) {
				c.dropLastLine()
				if err := c.send(" "); err != nil {
					return "", err
				}
			}
			quiet.Reset(settle)
		case <-quiet.C:
			last := lastLine(c.buf)
			if confirmRE.MatchString(last) && c.asked == "" {
				// The switch wants a single key, no Enter. Anything
				// but "y" counts as no.
				c.asked = strings.TrimSpace(clean([]byte(last)))
				answer := "n"
				if c.confirm {
					answer = "y"
				}
				c.cfg.Logf("switch asks %q, answering %q", c.asked, answer)
				if err := c.send(answer); err != nil {
					return "", err
				}
				continue
			}
			if done(last) {
				return last, nil
			}
		case <-deadline.C:
			return "", fmt.Errorf("timed out after %s; last output: %q", timeout, tail(Redact(clean(c.buf)), 200))
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// takeOutput returns the buffered text minus the echoed command and the
// trailing prompt line, and clears the buffer.
func (c *Client) takeOutput(cmd string) string {
	lines := strings.Split(clean(c.buf), "\n")
	c.buf = nil
	if len(lines) > 0 {
		lines = lines[:len(lines)-1] // prompt
	}
	if len(lines) > 0 && strings.Contains(lines[0], strings.TrimSpace(cmd)) {
		lines = lines[1:] // echo
	}
	return strings.Join(lines, "\n")
}

func (c *Client) dropLastLine() {
	if i := lastIndexByte(c.buf, '\n'); i >= 0 {
		c.buf = c.buf[:i+1]
	} else {
		c.buf = c.buf[:0]
	}
}

func lastIndexByte(b []byte, ch byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == ch {
			return i
		}
	}
	return -1
}

func lastLine(b []byte) string {
	s := clean(b)
	return s[strings.LastIndexByte(s, '\n')+1:]
}

// clean normalises terminal output: drops ANSI sequences, applies
// backspaces and carriage-return overwrites (the pager and progress spinners
// use both), and leaves "\n" line endings.
func clean(b []byte) string {
	s := ansiRE.ReplaceAllString(string(b), "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		l = overwrite(l)
		if strings.IndexByte(l, '\b') >= 0 {
			var out []byte
			for k := 0; k < len(l); k++ {
				if l[k] == '\b' {
					if len(out) > 0 {
						out = out[:len(out)-1]
					}
					continue
				}
				out = append(out, l[k])
			}
			l = string(out)
		}
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.Join(lines, "\n")
}

// overwrite applies the carriage returns within one line: what follows one
// replaces the line. Blanks only do if they cover the text, as when the pager
// prompt is wiped; `show public-key user` ends each key with "\r ", which
// must not take the end of the key with it.
func overwrite(l string) string {
	parts := strings.Split(l, "\r")
	cur := parts[0]
	for _, p := range parts[1:] {
		if strings.TrimSpace(p) == "" && (len(p) <= 1 || len(p) < len(strings.TrimRight(cur, " \t"))) {
			continue
		}
		cur = p
	}
	return cur
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// --------------------------------------------------------------------- auth

func (c *Client) authMethods(sshCfg *ssh.ClientConfig) (func(), error) {
	closer := func() {}
	c.tried = nil
	if len(c.cfg.PrivateKeyPEM) > 0 {
		signer, err := ssh.ParsePrivateKey(c.cfg.PrivateKeyPEM)
		if err != nil {
			return closer, fmt.Errorf("private_key: %w", err)
		}
		sshCfg.Auth = append(sshCfg.Auth, ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			c.offering(signer)
			return []ssh.Signer{signer}, nil
		}))
	}
	if c.cfg.UseAgent {
		sock := os.Getenv("SSH_AUTH_SOCK")
		if sock == "" {
			return closer, errors.New("use_ssh_agent is set but SSH_AUTH_SOCK is empty")
		}
		ac, err := net.Dial("unix", sock)
		if err != nil {
			return closer, fmt.Errorf("ssh agent: %w", err)
		}
		closer = func() { ac.Close() }
		var only ssh.PublicKey
		if c.cfg.AgentIdentity != "" {
			if only, _, _, _, err = ssh.ParseAuthorizedKey([]byte(c.cfg.AgentIdentity)); err != nil {
				return closer, fmt.Errorf("ssh agent identity: %w", err)
			}
		}
		sshCfg.Auth = append(sshCfg.Auth, ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			signers, err := agent.NewClient(ac).Signers()
			if err != nil {
				return nil, fmt.Errorf("ssh agent: %w", err)
			}
			if only == nil {
				c.offering(signers...)
				return signers, nil
			}
			for _, s := range signers {
				if string(s.PublicKey().Marshal()) == string(only.Marshal()) {
					c.offering(s)
					return []ssh.Signer{s}, nil
				}
			}
			return nil, fmt.Errorf("the ssh agent does not hold the key named by ssh_agent_identity_file, %s", ssh.FingerprintSHA256(only))
		}))
	}
	if c.cfg.Password != "" {
		pw := c.cfg.Password
		sshCfg.Auth = append(sshCfg.Auth,
			ssh.PasswordCallback(func() (string, error) {
				c.tried = append(c.tried, "the password")
				return pw, nil
			}),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = pw
				}
				return answers, nil
			}))
	}
	if len(sshCfg.Auth) == 0 {
		return closer, errors.New("no authentication configured: set password, private_key, or use_ssh_agent")
	}
	return closer, nil
}

// offering notes the keys handed to the SSH client, for the error message
// should the switch refuse them all.
func (c *Client) offering(signers ...ssh.Signer) {
	for _, s := range signers {
		k := s.PublicKey()
		d := "key " + ssh.FingerprintSHA256(k)
		if ak, ok := k.(*agent.Key); ok && ak.Comment != "" {
			d += fmt.Sprintf(" (%s)", ak.Comment)
		}
		c.tried = append(c.tried, d)
	}
}

func (c *Client) hostKeyPolicy(sshCfg *ssh.ClientConfig, addr string, remote net.Addr) error {
	switch {
	case c.cfg.InsecureIgnoreHostKey:
		sshCfg.HostKeyCallback = ssh.InsecureIgnoreHostKey()
		return nil

	case c.cfg.HostKey != "":
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(c.cfg.HostKey))
		if err != nil {
			return fmt.Errorf("host_key: %w", err)
		}
		sshCfg.HostKeyCallback = ssh.FixedHostKey(key)
		sshCfg.HostKeyAlgorithms = algorithmsFor(key.Type())
		return nil
	}

	file := c.cfg.KnownHostsFile
	if file == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		file = filepath.Join(home, ".ssh", "known_hosts")
	}
	cb, err := knownhosts.New(file)
	if err != nil {
		return fmt.Errorf("known_hosts: %w", err)
	}
	sshCfg.HostKeyCallback = cb

	// Ask the known_hosts database which key types it holds for this host
	// and only negotiate those. Otherwise the server may present a key type
	// we have no record of, which looks like a changed host key.
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	probe, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	var keyErr *knownhosts.KeyError
	if errors.As(cb(addr, remote, probe), &keyErr) {
		for _, k := range keyErr.Want {
			sshCfg.HostKeyAlgorithms = append(sshCfg.HostKeyAlgorithms, algorithmsFor(k.Key.Type())...)
		}
	}
	if len(sshCfg.HostKeyAlgorithms) == 0 {
		return fmt.Errorf("no host key for %s in %s; add one (ssh-keyscan) or set host_key", addr, file)
	}
	return nil
}

func algorithmsFor(keyType string) []string {
	if keyType == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{keyType}
}

// TestedFirmware is the firmware this code was written and checked against,
// as `show version` reports it. Command syntax, defaults and the
// running-config format are those of this version.
const TestedFirmware = "FSOS Operation Code 1.7.7 (Loader 1.4, hardware 1.0)"
