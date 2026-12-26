// Package provider implements the fs3900 OpenTofu provider.
package provider

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

type fs3900Provider struct {
	version string
}

func New(version string) func() provider.Provider {
	return func() provider.Provider { return &fs3900Provider{version: version} }
}

type providerModel struct {
	Host                  types.String `tfsdk:"host"`
	Port                  types.Int64  `tfsdk:"port"`
	Username              types.String `tfsdk:"username"`
	Password              types.String `tfsdk:"password"`
	PrivateKey            types.String `tfsdk:"private_key"`
	PrivateKeyFile        types.String `tfsdk:"private_key_file"`
	UseSSHAgent           types.Bool   `tfsdk:"use_ssh_agent"`
	SSHAgentIdentityFile  types.String `tfsdk:"ssh_agent_identity_file"`
	EnablePassword        types.String `tfsdk:"enable_password"`
	KnownHostsFile        types.String `tfsdk:"known_hosts_file"`
	HostKey               types.String `tfsdk:"host_key"`
	InsecureIgnoreHostKey types.Bool   `tfsdk:"insecure_ignore_host_key"`
	StrictErrors          types.Bool   `tfsdk:"strict_errors"`
	Timeout               types.Int64  `tfsdk:"timeout"`
}

func (p *fs3900Provider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "fs3900"
	resp.Version = p.version
}

func (p *fs3900Provider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages an FS S3900 series switch through its CLI over SSH. " +
			"Written and checked against an S3900-24T4S running " + cli.TestedFirmware + "; another firmware version " +
			"may accept or print commands differently, and the provider does not check the version. " +
			"Every argument can also be set with the environment variable named in its description.",
		Attributes: map[string]schema.Attribute{
			"host": schema.StringAttribute{
				Optional:    true,
				Description: "Switch address. Env: FS3900_HOST.",
			},
			"port": schema.Int64Attribute{
				Optional:    true,
				Description: "SSH port (default 22). Env: FS3900_PORT.",
			},
			"username": schema.StringAttribute{
				Optional:    true,
				Description: "Login user. Env: FS3900_USERNAME.",
			},
			"password": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Login password. Env: FS3900_PASSWORD.",
			},
			"private_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "PEM private key for public-key login. Env: FS3900_PRIVATE_KEY.",
			},
			"private_key_file": schema.StringAttribute{
				Optional:    true,
				Description: "Path to a PEM private key. Env: FS3900_PRIVATE_KEY_FILE.",
			},
			"use_ssh_agent": schema.BoolAttribute{
				Optional:    true,
				Description: "Offer the keys held by the SSH agent at SSH_AUTH_SOCK. Env: FS3900_USE_SSH_AGENT.",
			},
			"ssh_agent_identity_file": schema.StringAttribute{
				Optional: true,
				Description: "Public key file (.pub) naming the one agent key to use, like ssh's IdentityFile with IdentitiesOnly. " +
					"Set it when the agent holds more than a few keys. Env: FS3900_SSH_AGENT_IDENTITY_FILE.",
			},
			"enable_password": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "Password for `enable`, if the login lands in unprivileged mode. Env: FS3900_ENABLE_PASSWORD.",
			},
			"known_hosts_file": schema.StringAttribute{
				Optional:    true,
				Description: "known_hosts file used to verify the switch (default ~/.ssh/known_hosts). Env: FS3900_KNOWN_HOSTS_FILE.",
			},
			"host_key": schema.StringAttribute{
				Optional:    true,
				Description: "Expected host public key in authorized_keys format, e.g. `ssh-ed25519 AAAA...`. Overrides known_hosts_file. Env: FS3900_HOST_KEY.",
			},
			"strict_errors": schema.BoolAttribute{
				Optional: true,
				Description: "Treat any output from a configuration command as a failure (default true). " +
					"Every configuration command seen on this switch prints nothing on success. " +
					"Set to false to fail only on output that looks like an error. Env: FS3900_STRICT_ERRORS.",
			},
			"insecure_ignore_host_key": schema.BoolAttribute{
				Optional:    true,
				Description: "Skip host key verification. Env: FS3900_INSECURE_IGNORE_HOST_KEY.",
			},
			"timeout": schema.Int64Attribute{
				Optional:    true,
				Description: "Seconds to wait for the switch to answer a command (default 30). Env: FS3900_TIMEOUT.",
			},
		},
	}
}

func (p *fs3900Provider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}

	str := func(v types.String, env string) string {
		if !v.IsNull() && !v.IsUnknown() {
			return v.ValueString()
		}
		return os.Getenv(env)
	}
	num := func(v types.Int64, env string, attr string) int {
		if !v.IsNull() && !v.IsUnknown() {
			return int(v.ValueInt64())
		}
		s := os.Getenv(env)
		if s == "" {
			return 0
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attr), "Invalid "+env, err.Error())
		}
		return n
	}
	flagDef := func(v types.Bool, env string, attr string, def bool) bool {
		if !v.IsNull() && !v.IsUnknown() {
			return v.ValueBool()
		}
		s := os.Getenv(env)
		if s == "" {
			return def
		}
		b, err := strconv.ParseBool(s)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root(attr), "Invalid "+env, err.Error())
		}
		return b
	}
	flag := func(v types.Bool, env string, attr string) bool { return flagDef(v, env, attr, false) }

	cfg := cli.Config{
		Host:                  str(m.Host, "FS3900_HOST"),
		Port:                  num(m.Port, "FS3900_PORT", "port"),
		Username:              str(m.Username, "FS3900_USERNAME"),
		Password:              str(m.Password, "FS3900_PASSWORD"),
		PrivateKeyPEM:         []byte(str(m.PrivateKey, "FS3900_PRIVATE_KEY")),
		UseAgent:              flag(m.UseSSHAgent, "FS3900_USE_SSH_AGENT", "use_ssh_agent"),
		EnablePassword:        str(m.EnablePassword, "FS3900_ENABLE_PASSWORD"),
		KnownHostsFile:        str(m.KnownHostsFile, "FS3900_KNOWN_HOSTS_FILE"),
		HostKey:               str(m.HostKey, "FS3900_HOST_KEY"),
		InsecureIgnoreHostKey: flag(m.InsecureIgnoreHostKey, "FS3900_INSECURE_IGNORE_HOST_KEY", "insecure_ignore_host_key"),
		StrictErrors:          flagDef(m.StrictErrors, "FS3900_STRICT_ERRORS", "strict_errors", true),
		Timeout:               time.Duration(num(m.Timeout, "FS3900_TIMEOUT", "timeout")) * time.Second,
		Logf: func(format string, args ...any) {
			tflog.Debug(ctx, fmt.Sprintf(format, args...))
		},
	}
	if file := str(m.PrivateKeyFile, "FS3900_PRIVATE_KEY_FILE"); file != "" && len(cfg.PrivateKeyPEM) == 0 {
		pem, err := os.ReadFile(file)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("private_key_file"), "Cannot read private key", err.Error())
		}
		cfg.PrivateKeyPEM = pem
	}
	if file := str(m.SSHAgentIdentityFile, "FS3900_SSH_AGENT_IDENTITY_FILE"); file != "" {
		pub, err := os.ReadFile(file)
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("ssh_agent_identity_file"), "Cannot read public key", err.Error())
		}
		cfg.AgentIdentity = string(pub)
		cfg.UseAgent = true
	}
	if cfg.Host == "" {
		resp.Diagnostics.AddAttributeError(path.Root("host"), "Missing host", "Set host or FS3900_HOST.")
	}
	if cfg.Username == "" {
		resp.Diagnostics.AddAttributeError(path.Root("username"), "Missing username", "Set username or FS3900_USERNAME.")
	}
	if resp.Diagnostics.HasError() {
		return
	}

	// The connection is opened on first use, so `tofu validate` and plans
	// with nothing to read never touch the switch.
	client := cli.New(cfg)
	resp.ResourceData = client
	resp.DataSourceData = client
}

func (p *fs3900Provider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newVLANResource,
		newInterfaceResource,
		newSaveConfigResource,
		newConfigLinesResource,
		newTimeResource,
		newDNSResource,
		newSystemResource,
		newLoggingResource,
		newServicesResource,
		newSNMPCommunityResource,
		newSNMPCommunitiesResource,
		newPortChannelResource,
		newSpanningTreeResource,
		newLoopbackDetectionResource,
		newIGMPSnoopingResource,
		newIGMPSnoopingVLANResource,
		newMLDSnoopingResource,
		newMLDSnoopingVLANResource,
		newVoiceVLANResource,
		newARPInspectionResource,
		newSourceBindingResource,
		newIPv6SourceBindingResource,
		newQoSQueueMapResource,
		newDoSProtectionResource,
		newCPUGuardResource,
		newUtilizationAlarmResource,
		newRMONEventResource,
		newRMONAlarmResource,
		newRMONHistoryResource,
		newRMONStatisticsResource,
		newDHCPSnoopingResource,
		newStaticMACResource,
		newMirrorSessionResource,
		newStaticRouteResource,
		newACLResource,
		newVLANInterfaceResource,
		newVLANInterfaceIPv6Resource,
		newUserResource,
		newSNMPTrapTargetResource,
		newLLDPResource,
		newSNMPViewResource,
		newSNMPGroupResource,
		newSNMPUserResource,
		newMSTConfigurationResource,
		newMSTInstanceResource,
		newMSTPortResource,
		newManagementFilterResource,
		newManagementAddressResource,
	}
}

func (p *fs3900Provider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newRunningConfigDataSource,
		newLoginKeysDataSource,
	}
}

// clientFrom extracts the shared client handed out by Configure.
func clientFrom(data any) (*cli.Client, string) {
	if data == nil {
		return nil, "" // provider not configured yet
	}
	c, ok := data.(*cli.Client)
	if !ok {
		return nil, fmt.Sprintf("unexpected provider data type %T", data)
	}
	return c, ""
}
