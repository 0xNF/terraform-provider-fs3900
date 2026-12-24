package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// Who may log in, from where, and the address of the out-of-band port.

// --------------------------------------------------------------------- user

type userResource struct{ client *cli.Client }

func newUserResource() resource.Resource { return &userResource{} }

var (
	_ resource.ResourceWithConfigure   = (*userResource)(nil)
	_ resource.ResourceWithImportState = (*userResource)(nil)
)

type userModel struct {
	Name         types.String `tfsdk:"name"`
	Privilege    types.Int64  `tfsdk:"privilege"`
	PasswordHash types.String `tfsdk:"password_hash"`
}

var (
	userNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	hashRE     = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func (r *userResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user"
}

func (r *userResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A local login account. The password is given as the hash the switch stores and prints " +
			"(`username NAME password 7 <hash>` in the running-config), so it reads back exactly as written; " +
			"clear-text passwords are not supported. The hash is the unsalted MD5 of the password in lower-case hex " +
			"(`printf %s 'password' | md5sum`), so it is easy to brute-force: keep it as secret as the password. " +
			"The hash is required because the switch makes an account created without a password passwordless. " +
			"The account the provider itself logs in as can be imported and read, but not changed or deleted. " +
			"Import with the user name.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				Required:      true,
				Description:   "User name.",
				Validators:    []validator.String{stringvalidator.RegexMatches(userNameRE, "letters, digits, `_`, `.` and `-` only")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"privilege": schema.Int64Attribute{
				Required:    true,
				Description: "Privilege level, 0 to 15. 15 is full access.",
				Validators:  []validator.Int64{int64validator.Between(0, 15)},
			},
			"password_hash": schema.StringAttribute{
				Required:    true,
				Sensitive:   true,
				Description: "The password as the switch stores it: 32 lower-case hex digits.",
				Validators:  []validator.String{stringvalidator.RegexMatches(hashRE, "must be 32 lower-case hex digits, as printed after `password 7`")},
			},
		},
	}
}

func (r *userResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// read returns the account as the switch has it. hash is "" for an account
// without a password line (`nopassword`).
func (r *userResource) read(ctx context.Context, name string) (found bool, privilege int64, hash string, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, 0, "", err
	}
	for _, v := range valuesOf(rc, "username "+name) {
		f := strings.Fields(v)
		switch {
		case len(f) == 2 && f[0] == "privilege":
			n, _ := strconv.Atoi(f[1])
			found, privilege = true, int64(n)
		case len(f) == 3 && f[0] == "password" && f[1] == "7":
			found, hash = true, f[2]
		case len(f) == 1 && f[0] == "nopassword":
			found = true
		}
	}
	return found, privilege, hash, nil
}

func (r *userResource) apply(ctx context.Context, m *userModel, cmds []string) error {
	if err := r.client.Configure(ctx, nil, cmds); err != nil {
		return err
	}
	found, priv, hash, err := r.read(ctx, m.Name.ValueString())
	if err != nil {
		return err
	}
	// Never put the hash in a message of our own.
	if !found || priv != m.Privilege.ValueInt64() || hash != m.PasswordHash.ValueString() {
		return fmt.Errorf("after the change the switch reports the account as present=%v, privilege=%d, password hash matches=%v",
			found, priv, hash == m.PasswordHash.ValueString())
	}
	return nil
}

func (r *userResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m userModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := m.Name.ValueString()
	if found, _, _, err := r.read(ctx, name); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if found {
		resp.Diagnostics.AddError("User already exists", fmt.Sprintf("User %q is already configured. Import it instead.", name))
		return
	}
	// Password first: created by its privilege line alone, the account
	// would exist without a password until the next command.
	err := r.apply(ctx, &m, []string{
		fmt.Sprintf("username %s password 7 %s", name, m.PasswordHash.ValueString()),
		fmt.Sprintf("username %s privilege %d", name, m.Privilege.ValueInt64()),
	})
	if err != nil {
		// Do not leave a half-made account behind.
		_ = r.client.Configure(ctx, nil, []string{"no username " + name})
		resp.Diagnostics.AddError("Cannot create user", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *userResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m userModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, priv, hash, err := r.read(ctx, m.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	m.Privilege, m.PasswordHash = types.Int64Value(priv), types.StringValue(hash)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *userResource) own(name string) bool { return name == r.client.Username() }

func (r *userResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, old userModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &old)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := m.Name.ValueString()
	if r.own(name) {
		resp.Diagnostics.AddError("Refusing to change the provider's own account",
			fmt.Sprintf("%q is the account this provider logs in as. Changing its privilege or password could lock it out; do that at the console.", name))
		return
	}
	var cmds []string
	if !m.PasswordHash.Equal(old.PasswordHash) {
		cmds = append(cmds, fmt.Sprintf("username %s password 7 %s", name, m.PasswordHash.ValueString()))
	}
	if !m.Privilege.Equal(old.Privilege) {
		cmds = append(cmds, fmt.Sprintf("username %s privilege %d", name, m.Privilege.ValueInt64()))
	}
	if err := r.apply(ctx, &m, cmds); err != nil {
		resp.Diagnostics.AddError("Cannot update user", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *userResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m userModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := m.Name.ValueString()
	if r.own(name) {
		resp.Diagnostics.AddError("Refusing to delete the provider's own account",
			fmt.Sprintf("%q is the account this provider logs in as. Use `tofu state rm` to stop managing it.", name))
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no username " + name}); err != nil {
		resp.Diagnostics.AddError("Cannot delete user", err.Error())
	}
}

func (r *userResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}

// -------------------------------------------------------- management filter

type managementFilterResource struct{ client *cli.Client }

func newManagementFilterResource() resource.Resource { return &managementFilterResource{} }

var (
	_ resource.ResourceWithConfigure   = (*managementFilterResource)(nil)
	_ resource.ResourceWithImportState = (*managementFilterResource)(nil)
)

type managementFilterModel struct {
	ID      types.String `tfsdk:"id"`
	Service types.String `tfsdk:"service"`
	Start   types.String `tfsdk:"start"`
	End     types.String `tfsdk:"end"`
}

func (m *managementFilterModel) line() string {
	return fmt.Sprintf("management %s-client %s %s", m.Service.ValueString(), m.Start.ValueString(), m.End.ValueString())
}

func (r *managementFilterResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_management_filter"
}

func (r *managementFilterResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Description: "One range of client addresses allowed to reach a management service (`management http-client|snmp-client|telnet-client`). " +
			"A service with no ranges is open to all; its first range shuts everyone else out of it. " +
			"SSH logins were not affected by the `telnet` list when tried, but every change to that list ends the SSH sessions " +
			"that are open, the provider's included; the provider reconnects and checks the result. " +
			"Import with `service/start`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"service": schema.StringAttribute{
				Required:      true,
				Description:   "`http` (the web UI), `snmp` or `telnet`.",
				Validators:    []validator.String{stringvalidator.OneOf("http", "snmp", "telnet")},
				PlanModifiers: replace,
			},
			"start": schema.StringAttribute{
				Required:      true,
				Description:   "First address of the range.",
				Validators:    []validator.String{ipv4Validator{}},
				PlanModifiers: replace,
			},
			"end": schema.StringAttribute{
				Required:      true,
				Description:   "Last address of the range; the same as `start` for a single address.",
				Validators:    []validator.String{ipv4Validator{}},
				PlanModifiers: replace,
			},
		},
	}
}

func (r *managementFilterResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// end returns the end address of the range starting at start, or "".
func (r *managementFilterResource) end(ctx context.Context, service, start string) (string, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return "", err
	}
	for _, v := range valuesOf(rc, "management "+service+"-client "+start) {
		return v, nil
	}
	return "", nil
}

// send runs one filter command. The switch ends the session on changes to
// the telnet list, so that one goes through ConfigureDropping.
func (r *managementFilterResource) send(ctx context.Context, service, cmd string) error {
	if service == "telnet" {
		_, err := r.client.ConfigureDropping(ctx, cmd)
		return err
	}
	return r.client.Configure(ctx, nil, []string{cmd})
}

func (r *managementFilterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m managementFilterModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	svc, start := m.Service.ValueString(), m.Start.ValueString()
	if have, err := r.end(ctx, svc, start); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if have != "" {
		resp.Diagnostics.AddError("Range already exists", fmt.Sprintf("A %s range starting at %s is already configured. Import it instead.", svc, start))
		return
	}
	if err := r.send(ctx, svc, m.line()); err != nil {
		resp.Diagnostics.AddError("Cannot create management filter", err.Error())
		return
	}
	if have, err := r.end(ctx, svc, start); err != nil || have != m.End.ValueString() {
		resp.Diagnostics.AddError("Management filter missing after apply",
			fmt.Sprintf("`%s` is not in the running-config (found end %q, error %v).", m.line(), have, err))
		return
	}
	m.ID = types.StringValue(svc + "/" + start)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *managementFilterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m managementFilterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	svc, start, ok := strings.Cut(m.ID.ValueString(), "/")
	if !ok {
		resp.Diagnostics.AddError("Invalid id", "Expected `service/start`, e.g. `http/192.0.2.1`.")
		return
	}
	end, err := r.end(ctx, svc, start)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if end == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.Service, m.Start, m.End = types.StringValue(svc), types.StringValue(start), types.StringValue(end)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *managementFilterResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Not supported", "Every attribute of fs3900_management_filter forces replacement.")
}

func (r *managementFilterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m managementFilterModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// The removal form takes the start address only.
	cmd := fmt.Sprintf("no management %s-client %s", m.Service.ValueString(), m.Start.ValueString())
	if err := r.send(ctx, m.Service.ValueString(), cmd); err != nil {
		resp.Diagnostics.AddError("Cannot delete management filter", err.Error())
		return
	}
	if have, err := r.end(ctx, m.Service.ValueString(), m.Start.ValueString()); err != nil || have != "" {
		resp.Diagnostics.AddError("Management filter still present", fmt.Sprintf("`%s` did not remove the range (error %v).", cmd, err))
	}
}

func (r *managementFilterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ------------------------------------------------------- management address

type managementAddressResource struct{ client *cli.Client }

func newManagementAddressResource() resource.Resource { return &managementAddressResource{} }

var (
	_ resource.ResourceWithConfigure   = (*managementAddressResource)(nil)
	_ resource.ResourceWithImportState = (*managementAddressResource)(nil)
)

type managementAddressModel struct {
	ID      types.String `tfsdk:"id"`
	Address types.String `tfsdk:"address"`
	Netmask types.String `tfsdk:"netmask"`
}

const managementAddressPrefix = "management ip address"

func (r *managementAddressResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_management_address"
}

func (r *managementAddressResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The IPv4 address of the switch's out-of-band management port (`management ip address`, shown as the " +
			"\"Craft interface\"; 192.168.1.1/24 from the factory). It is not the in-band address in a VLAN: that is " +
			"`fs3900_vlan_interface`. One per switch; destroying the resource leaves the address as it is. Import with any id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"address": schema.StringAttribute{
				Required:    true,
				Description: "Address, e.g. `192.168.1.1`.",
				Validators:  []validator.String{ipv4Validator{}},
			},
			"netmask": schema.StringAttribute{
				Required:    true,
				Description: "Netmask, e.g. `255.255.255.0`.",
				Validators:  []validator.String{ipv4Validator{}},
			},
		},
	}
}

func (r *managementAddressResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func (r *managementAddressResource) read(ctx context.Context) (addr, mask string, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return "", "", err
	}
	for _, v := range valuesOf(rc, managementAddressPrefix) {
		addr, mask, _ = strings.Cut(v, " ")
	}
	return addr, mask, nil
}

func (r *managementAddressResource) set(ctx context.Context, m *managementAddressModel) error {
	want := m.Address.ValueString() + " " + m.Netmask.ValueString()
	if peer, err := r.client.PeerIP(ctx); err != nil {
		return err
	} else if addr, _, err := r.read(ctx); err != nil {
		return err
	} else if addr == peer && addr != m.Address.ValueString() {
		return fmt.Errorf("this session is connected to %s, the address that would be replaced", peer)
	}
	if err := r.client.Configure(ctx, nil, []string{managementAddressPrefix + " " + want}); err != nil {
		return err
	}
	addr, mask, err := r.read(ctx)
	if err != nil {
		return err
	}
	if addr+" "+mask != want {
		return fmt.Errorf("the switch reports %q after setting %q", addr+" "+mask, want)
	}
	m.ID = types.StringValue("management_address")
	return nil
}

func (r *managementAddressResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m managementAddressModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot set management address", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *managementAddressResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m managementAddressModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	addr, mask, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if addr == "" {
		resp.State.RemoveResource(ctx)
		return
	}
	m.ID = types.StringValue("management_address")
	m.Address, m.Netmask = types.StringValue(addr), types.StringValue(mask)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *managementAddressResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m managementAddressModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot set management address", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Delete only forgets: the switch always has this address, and taking it
// away could cut off whoever relies on the out-of-band port.
func (r *managementAddressResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
}

func (r *managementAddressResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}
