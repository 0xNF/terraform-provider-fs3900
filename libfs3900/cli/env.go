package cli

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// ConfigFromEnv builds a Config from the FS3900_* environment variables,
// the same names the OpenTofu provider reads: FS3900_HOST, FS3900_PORT,
// FS3900_USERNAME, FS3900_PASSWORD, FS3900_HOST_KEY,
// FS3900_KNOWN_HOSTS_FILE, FS3900_USE_SSH_AGENT,
// FS3900_SSH_AGENT_IDENTITY_FILE and FS3900_PRIVATE_KEY_FILE.
//
// StrictErrors is left off: command-line tools built on this are used to
// find out what the switch prints. Set it on the result when any output
// from a config command should count as a failure.
func ConfigFromEnv() (Config, error) {
	port, _ := strconv.Atoi(os.Getenv("FS3900_PORT"))
	cfg := Config{
		Host:           os.Getenv("FS3900_HOST"),
		Port:           port,
		Username:       os.Getenv("FS3900_USERNAME"),
		Password:       os.Getenv("FS3900_PASSWORD"),
		HostKey:        os.Getenv("FS3900_HOST_KEY"),
		KnownHostsFile: os.Getenv("FS3900_KNOWN_HOSTS_FILE"),
		UseAgent:       os.Getenv("FS3900_USE_SSH_AGENT") != "",
		Timeout:        30 * time.Second,
	}
	if f := os.Getenv("FS3900_SSH_AGENT_IDENTITY_FILE"); f != "" {
		pub, err := os.ReadFile(f)
		if err != nil {
			return cfg, fmt.Errorf("FS3900_SSH_AGENT_IDENTITY_FILE: %w", err)
		}
		cfg.AgentIdentity, cfg.UseAgent = string(pub), true
	}
	if f := os.Getenv("FS3900_PRIVATE_KEY_FILE"); f != "" {
		pem, err := os.ReadFile(f)
		if err != nil {
			return cfg, fmt.Errorf("FS3900_PRIVATE_KEY_FILE: %w", err)
		}
		cfg.PrivateKeyPEM = pem
	}
	return cfg, nil
}
