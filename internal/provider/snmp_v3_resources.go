package provider

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// SNMP v3: views (OID subtrees), groups (a security level and the views it
// may read, write and be notified about) and users (a member of a group,
// with keys). All three are plain global lines.

var (
	oidRE    = regexp.MustCompile(`^\d+(\.\d+)*(\.\*)?$`)
	replaceS = []planmodifier.String{stringplanmodifier.RequiresReplace()}
)

func nameAttr(description string) schema.StringAttribute {
	return schema.StringAttribute{
		Required:      true,
		Description:   description,
		Validators:    []validator.String{stringvalidator.RegexMatches(userNameRE, "letters, digits, `_`, `.` and `-` only")},
		PlanModifiers: replaceS,
	}
}

func configureClient(req resource.ConfigureRequest, resp *resource.ConfigureResponse) *cli.Client {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	return c
}

// --------------------------------------------------------------- snmp view

type snmpViewResource struct{ client *cli.Client }

func newSNMPViewResource() resource.Resource { return &snmpViewResource{} }

var (
	_ resource.ResourceWithConfigure   = (*snmpViewResource)(nil)
	_ resource.ResourceWithImportState = (*snmpViewResource)(nil)
)

type snmpViewModel struct {
	Name     types.String `tfsdk:"name"`
	Included types.Set    `tfsdk:"included"`
	Excluded types.Set    `tfsdk:"excluded"`
}

func (r *snmpViewResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snmp_view"
}

func (r *snmpViewResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	oids := func(description string, required bool) schema.SetAttribute {
		a := schema.SetAttribute{
			ElementType: types.StringType,
			Description: description,
			Validators:  []validator.Set{setvalidator.ValueStringsAre(stringvalidator.RegexMatches(oidRE, "must be a numeric OID such as 1.3.6.1.2.1"))},
		}
		if required {
			a.Required = true
			a.Validators = append(a.Validators, setvalidator.SizeAtLeast(1))
		} else {
			a.Optional, a.Computed = true, true
			a.Default = setdefault.StaticValue(types.SetValueMust(types.StringType, nil))
		}
		return a
	}
	resp.Schema = schema.Schema{
		Description: "An SNMP view: OID subtrees a group may see (`snmp-server view`). Import with the view name.",
		Attributes: map[string]schema.Attribute{
			"name":     nameAttr("View name."),
			"included": oids("OID subtrees in the view, e.g. `1.3.6.1.2.1`.", true),
			"excluded": oids("OID subtrees cut out of it again.", false),
		},
	}
}

func (r *snmpViewResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req, resp)
}

// read returns OID -> "included" or "excluded".
func (r *snmpViewResource) read(ctx context.Context, name string) (map[string]string, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, v := range valuesOf(rc, "snmp-server view "+name) {
		if f := strings.Fields(v); len(f) == 2 {
			out[f[0]] = f[1]
		}
	}
	return out, nil
}

func (r *snmpViewResource) apply(ctx context.Context, m *snmpViewModel, diags *diag.Diagnostics) {
	name := m.Name.ValueString()
	want := map[string]string{}
	var inc, exc []string
	diags.Append(m.Included.ElementsAs(ctx, &inc, false)...)
	diags.Append(m.Excluded.ElementsAs(ctx, &exc, false)...)
	for _, o := range inc {
		want[o] = "included"
	}
	for _, o := range exc {
		if want[o] != "" {
			diags.AddError("OID both included and excluded", o)
		}
		want[o] = "excluded"
	}
	if diags.HasError() {
		return
	}
	have, err := r.read(ctx, name)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	var cmds []string
	for _, o := range sortedOIDs(want) {
		if have[o] != want[o] {
			cmds = append(cmds, fmt.Sprintf("snmp-server view %s %s %s", name, o, want[o]))
		}
	}
	for _, o := range sortedOIDs(have) {
		if want[o] == "" {
			cmds = append(cmds, fmt.Sprintf("no snmp-server view %s %s", name, o))
		}
	}
	if err := r.client.Configure(ctx, nil, cmds); err != nil {
		diags.AddError("Cannot configure SNMP view", err.Error())
		return
	}
	got, err := r.read(ctx, name)
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		diags.AddError("SNMP view differs after apply", fmt.Sprintf("Wanted %v, the switch reports %v (%v).", want, got, err))
	}
}

func sortedOIDs(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func (r *snmpViewResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m snmpViewModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if have, err := r.read(ctx, m.Name.ValueString()); err == nil && len(have) > 0 {
		resp.Diagnostics.AddError("View already exists", fmt.Sprintf("SNMP view %q is already configured. Import it instead.", m.Name.ValueString()))
		return
	}
	r.apply(ctx, &m, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *snmpViewResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m snmpViewModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	have, err := r.read(ctx, m.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if len(have) == 0 {
		resp.State.RemoveResource(ctx)
		return
	}
	inc, exc := []string{}, []string{}
	for _, o := range sortedOIDs(have) {
		if have[o] == "included" {
			inc = append(inc, o)
		} else {
			exc = append(exc, o)
		}
	}
	var d diag.Diagnostics
	m.Included, d = types.SetValueFrom(ctx, types.StringType, inc)
	resp.Diagnostics.Append(d...)
	m.Excluded, d = types.SetValueFrom(ctx, types.StringType, exc)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpViewResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m snmpViewModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.apply(ctx, &m, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *snmpViewResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m snmpViewModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no snmp-server view " + m.Name.ValueString()}); err != nil {
		resp.Diagnostics.AddError("Cannot delete SNMP view", err.Error())
	}
}

func (r *snmpViewResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}

// -------------------------------------------------------------- snmp group

type snmpGroupResource struct{ client *cli.Client }

func newSNMPGroupResource() resource.Resource { return &snmpGroupResource{} }

var (
	_ resource.ResourceWithConfigure   = (*snmpGroupResource)(nil)
	_ resource.ResourceWithImportState = (*snmpGroupResource)(nil)
)

type snmpGroupModel struct {
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	SecurityLevel types.String `tfsdk:"security_level"`
	ReadView      types.String `tfsdk:"read_view"`
	WriteView     types.String `tfsdk:"write_view"`
	NotifyView    types.String `tfsdk:"notify_view"`
}

func (m *snmpGroupModel) key() string {
	return fmt.Sprintf("snmp-server group %s v3 %s", m.Name.ValueString(), m.SecurityLevel.ValueString())
}

func (m *snmpGroupModel) line() string {
	l := m.key()
	for _, v := range []struct{ word, view string }{
		{"read", m.ReadView.ValueString()}, {"write", m.WriteView.ValueString()}, {"notify", m.NotifyView.ValueString()},
	} {
		if v.view != "" {
			l += " " + v.word + " " + v.view
		}
	}
	return l
}

func (r *snmpGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snmp_group"
}

func (r *snmpGroupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	view := func(what string) schema.StringAttribute {
		return schema.StringAttribute{
			Optional: true, Computed: true,
			Default:     stringdefault.StaticString(""),
			Description: "Name of the fs3900_snmp_view members may " + what + "; \"\" for none.",
			Validators:  []validator.String{stringvalidator.RegexMatches(regexp.MustCompile(`^[A-Za-z0-9_.-]*$`), "letters, digits, `_`, `.` and `-` only")},
		}
	}
	resp.Schema = schema.Schema{
		Description: "An SNMP v3 group: a security level and the views its users get (`snmp-server group NAME v3 ...`). " +
			"Import with `name/security_level`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": nameAttr("Group name."),
			"security_level": schema.StringAttribute{
				Required:      true,
				Description:   "`noauth`, `auth` (authentication only) or `priv` (authentication and encryption).",
				Validators:    []validator.String{stringvalidator.OneOf("noauth", "auth", "priv")},
				PlanModifiers: replaceS,
			},
			"read_view":   view("read"),
			"write_view":  view("write"),
			"notify_view": view("be notified about"),
		},
	}
}

func (r *snmpGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req, resp)
}

// read fills the views from the switch; found is false without the group.
func (r *snmpGroupResource) read(ctx context.Context, m *snmpGroupModel) (bool, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, err
	}
	for _, l := range rc.LinesIn("") {
		if l != m.key() && !strings.HasPrefix(l, m.key()+" ") {
			continue
		}
		views := map[string]string{}
		f := strings.Fields(strings.TrimPrefix(l, m.key()))
		for i := 0; i+1 < len(f); i += 2 {
			views[f[i]] = f[i+1]
		}
		m.ReadView, m.WriteView, m.NotifyView = types.StringValue(views["read"]), types.StringValue(views["write"]), types.StringValue(views["notify"])
		return true, nil
	}
	return false, nil
}

func (r *snmpGroupResource) set(ctx context.Context, m *snmpGroupModel, exists bool) error {
	var cmds []string
	if exists {
		// Remove first: whether a second line replaces all three views
		// was not tried.
		cmds = append(cmds, "no "+m.key())
	}
	cmds = append(cmds, m.line())
	if err := r.client.Configure(ctx, nil, cmds); err != nil {
		return err
	}
	got := *m
	if found, err := r.read(ctx, &got); err != nil {
		return err
	} else if !found || got.line() != m.line() {
		return fmt.Errorf("wanted `%s`, the switch has `%s` (present: %v)", m.line(), got.line(), found)
	}
	m.ID = types.StringValue(m.Name.ValueString() + "/" + m.SecurityLevel.ValueString())
	return nil
}

func (r *snmpGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m snmpGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	probe := m
	if found, err := r.read(ctx, &probe); err == nil && found {
		resp.Diagnostics.AddError("Group already exists", fmt.Sprintf("`%s` is already configured. Import it instead.", m.key()))
		return
	}
	if err := r.set(ctx, &m, false); err != nil {
		resp.Diagnostics.AddError("Cannot create SNMP group", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m snmpGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if name, level, ok := strings.Cut(m.ID.ValueString(), "/"); ok {
		m.Name, m.SecurityLevel = types.StringValue(name), types.StringValue(level)
	}
	found, err := r.read(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m snmpGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m, true); err != nil {
		resp.Diagnostics.AddError("Cannot update SNMP group", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m snmpGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no " + m.key()}); err != nil {
		resp.Diagnostics.AddError("Cannot delete SNMP group", err.Error())
	}
}

func (r *snmpGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if _, _, ok := strings.Cut(req.ID, "/"); !ok {
		resp.Diagnostics.AddError("Invalid import id", "Expected `name/security_level`, e.g. `monitoring/priv`.")
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// --------------------------------------------------------------- snmp user

type snmpUserResource struct{ client *cli.Client }

func newSNMPUserResource() resource.Resource { return &snmpUserResource{} }

var (
	_ resource.ResourceWithConfigure      = (*snmpUserResource)(nil)
	_ resource.ResourceWithImportState    = (*snmpUserResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*snmpUserResource)(nil)
	_ resource.ResourceWithValidateConfig = (*snmpUserResource)(nil)
)

type snmpUserModel struct {
	Name         types.String `tfsdk:"name"`
	Group        types.String `tfsdk:"group"`
	AuthProtocol types.String `tfsdk:"auth_protocol"`
	AuthKey      types.String `tfsdk:"auth_key"`
	PrivProtocol types.String `tfsdk:"priv_protocol"`
	PrivKey      types.String `tfsdk:"priv_key"`
	// The passwords are write-only: read from the config, never in a plan
	// or the state. The version records which one the keys come from.
	AuthPasswordWO    types.String `tfsdk:"auth_password_wo"`
	PrivPasswordWO    types.String `tfsdk:"priv_password_wo"`
	PasswordWOVersion types.Int64  `tfsdk:"password_wo_version"`
}

// rest is what follows `snmp-server usm-user NAME ` in the running-config.
func (m *snmpUserModel) rest() string {
	s := fmt.Sprintf("%s v3 encrypted auth %s %s", m.Group.ValueString(), m.AuthProtocol.ValueString(), m.AuthKey.ValueString())
	if m.PrivProtocol.ValueString() != "" {
		s += fmt.Sprintf(" priv %s %s", m.PrivProtocol.ValueString(), m.PrivKey.ValueString())
	}
	return s
}

func (r *snmpUserResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snmp_user"
}

func (r *snmpUserResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	key := func(description string) schema.StringAttribute {
		return schema.StringAttribute{
			Optional: true, Computed: true, Sensitive: true,
			Description: description + " As the switch prints it after `encrypted`: lower-case hex (32 digits for md5, 40 for sha). " +
				"Read from the switch when passwords are given instead.",
			Validators: []validator.String{hexKeySecret},
		}
	}
	password := func(description string) schema.StringAttribute {
		return schema.StringAttribute{
			Optional: true, Sensitive: true, WriteOnly: true,
			Description: description + " At least 8 characters. Write-only: it is sent when the user is created or " +
				"`password_wo_version` changes, and is not kept in the state. Needs OpenTofu 1.11 or later.",
			Validators: []validator.String{v3PasswordRE},
		}
	}
	resp.Schema = schema.Schema{
		Description: "An SNMP v3 user with authentication (`snmp-server usm-user NAME GROUP v3 ...`). " +
			"Give either passwords (`auth_password_wo`, `priv_password_wo` and `password_wo_version`) or keys (`auth_key`, `priv_key`). " +
			"The switch keeps keys derived from the password and its own SNMP engine ID, and these are what the state holds, so they " +
			"do not carry over to another switch. With passwords, a key changed on the switch shows up as a change of " +
			"`password_wo_version`, and applying it sets the passwords again. Import with the user name; importing a user and then " +
			"giving passwords sets them once more.",
		Attributes: map[string]schema.Attribute{
			"name": nameAttr("User name."),
			"group": schema.StringAttribute{
				Required:    true,
				Description: "Name of the fs3900_snmp_group the user belongs to.",
				Validators:  []validator.String{stringvalidator.RegexMatches(userNameRE, "letters, digits, `_`, `.` and `-` only")},
			},
			"auth_protocol": schema.StringAttribute{
				Required:    true,
				Description: "`md5` or `sha`.",
				Validators:  []validator.String{stringvalidator.OneOf("md5", "sha")},
			},
			"auth_key": key("Authentication key."),
			"priv_protocol": schema.StringAttribute{
				Optional: true, Computed: true,
				Default:     stringdefault.StaticString(""),
				Description: "Encryption: `des56`, `3des`, `aes128`, `aes192` or `aes256`; \"\" for none.",
				Validators:  []validator.String{stringvalidator.OneOf("", "des56", "3des", "aes128", "aes192", "aes256")},
			},
			"priv_key":         key("Encryption key; set together with `priv_protocol`."),
			"auth_password_wo": password("Authentication password."),
			"priv_password_wo": password("Encryption password; set together with `priv_protocol`."),
			"password_wo_version": schema.Int64Attribute{
				Optional:    true,
				Description: "Any number, required with passwords. Change it to have changed passwords sent to the switch.",
			},
		},
	}
}

// ValidateConfig checks that there is one source for each key.
func (r *snmpUserResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m snmpUserModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	bad := func(attr, msg string) {
		resp.Diagnostics.AddAttributeError(path.Root(attr), "Invalid combination", msg)
	}
	passwords := !m.AuthPasswordWO.IsNull()
	switch {
	case m.AuthKey.IsUnknown() || m.AuthPasswordWO.IsUnknown():
		// A variable without a value yet may turn out null.
	case m.AuthKey.IsNull() == m.AuthPasswordWO.IsNull():
		bad("auth_key", "Set exactly one of auth_key and auth_password_wo.")
	case passwords && !m.PrivKey.IsNull() || !passwords && !m.PrivPasswordWO.IsNull():
		bad("priv_key", "Give both keys or both passwords; the switch does not take one of each.")
	}
	if passwords && m.PasswordWOVersion.IsNull() {
		bad("password_wo_version", "Required together with auth_password_wo.")
	}
	if !passwords && known(m.PasswordWOVersion) {
		bad("password_wo_version", "Only used with auth_password_wo.")
	}
	if !m.PrivProtocol.IsUnknown() && !m.PrivKey.IsUnknown() && !m.PrivPasswordWO.IsUnknown() &&
		(m.PrivProtocol.ValueString() == "") != (m.PrivKey.IsNull() && m.PrivPasswordWO.IsNull()) {
		bad("priv_protocol", "Set priv_protocol together with priv_key or priv_password_wo.")
	}
}

// ModifyPlan works out the keys when they are not in the config: unknown if
// the passwords are about to be sent, otherwise the ones the switch has.
func (r *snmpUserResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var config, plan, state snmpUserModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	exists := !req.State.Raw.IsNull()
	if exists {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	switch {
	case config.AuthPasswordWO.IsNull():
		if config.PrivKey.IsNull() {
			plan.PrivKey = types.StringValue("")
		}
	case !exists || sendsPasswords(&plan, &state):
		plan.AuthKey, plan.PrivKey = types.StringUnknown(), types.StringUnknown()
		if known(plan.PrivProtocol) && plan.PrivProtocol.ValueString() == "" {
			plan.PrivKey = types.StringValue("")
		}
	default:
		plan.AuthKey, plan.PrivKey = state.AuthKey, state.PrivKey
	}
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// sendsPasswords tells whether a change needs the passwords. Moving to
// another group does not: the keys can be sent again as they are.
func sendsPasswords(plan, state *snmpUserModel) bool {
	return !plan.Name.Equal(state.Name) || !plan.PasswordWOVersion.Equal(state.PasswordWOVersion) ||
		!plan.AuthProtocol.Equal(state.AuthProtocol) || !plan.PrivProtocol.Equal(state.PrivProtocol)
}

func (r *snmpUserResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req, resp)
}

func (r *snmpUserResource) read(ctx context.Context, m *snmpUserModel) (bool, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return false, err
	}
	for _, v := range valuesOf(rc, "snmp-server usm-user "+m.Name.ValueString()) {
		// <group> v3 encrypted auth <proto> <key> [priv <proto> <key>]
		f := strings.Fields(v)
		if len(f) < 2 || f[1] != "v3" {
			continue
		}
		m.Group = types.StringValue(f[0])
		m.AuthProtocol, m.AuthKey, m.PrivProtocol, m.PrivKey = types.StringValue(""), types.StringValue(""), types.StringValue(""), types.StringValue("")
		for i := 2; i+2 < len(f); i++ {
			switch f[i] {
			case "auth":
				m.AuthProtocol, m.AuthKey = types.StringValue(f[i+1]), types.StringValue(f[i+2])
			case "priv":
				m.PrivProtocol, m.PrivKey = types.StringValue(f[i+1]), types.StringValue(f[i+2])
			}
		}
		return true, nil
	}
	return false, nil
}

// set creates or replaces the user; a line for an existing user replaces it.
// The passwords come from the config and are only sent if the plan leaves the
// keys open.
func (r *snmpUserResource) set(ctx context.Context, m *snmpUserModel, config *snmpUserModel) error {
	cmd := "snmp-server usm-user " + m.Name.ValueString() + " "
	byPassword := m.AuthKey.IsUnknown()
	if byPassword {
		cmd += fmt.Sprintf("%s v3 auth %s %s", m.Group.ValueString(), m.AuthProtocol.ValueString(), config.AuthPasswordWO.ValueString())
		if p := m.PrivProtocol.ValueString(); p != "" {
			cmd += fmt.Sprintf(" priv %s %s", p, config.PrivPasswordWO.ValueString())
		}
	} else {
		cmd += m.rest()
	}
	// The library redacts passwords and keys in its errors.
	if err := r.client.Configure(ctx, nil, []string{cmd}); err != nil {
		return err
	}
	got := *m
	found, err := r.read(ctx, &got)
	if err != nil {
		return err
	}
	if byPassword {
		m.AuthKey, m.PrivKey = got.AuthKey, got.PrivKey
	}
	// Never put keys in a message of our own.
	if !found || got.rest() != m.rest() || m.AuthKey.ValueString() == "" {
		return fmt.Errorf("after the change the switch reports the user as present=%v, group=%s, auth=%s, priv=%q, keys match=%v",
			found, got.Group.ValueString(), got.AuthProtocol.ValueString(), got.PrivProtocol.ValueString(),
			got.AuthKey.Equal(m.AuthKey) && got.PrivKey.Equal(m.PrivKey))
	}
	return nil
}

func (r *snmpUserResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m, config snmpUserModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	probe := m
	if found, err := r.read(ctx, &probe); err == nil && found {
		resp.Diagnostics.AddError("User already exists", fmt.Sprintf("SNMP user %q is already configured. Import it instead.", m.Name.ValueString()))
		return
	}
	if err := r.set(ctx, &m, &config); err != nil {
		resp.Diagnostics.AddError("Cannot create SNMP user", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpUserResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m snmpUserModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	before := m
	found, err := r.read(ctx, &m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if !found {
		resp.State.RemoveResource(ctx)
		return
	}
	if !m.AuthKey.Equal(before.AuthKey) || !m.PrivKey.Equal(before.PrivKey) {
		// Someone changed the keys. They are not in a config that gives
		// passwords, so make the difference show through the version.
		m.PasswordWOVersion = types.Int64Null()
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpUserResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, config snmpUserModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.set(ctx, &m, &config); err != nil {
		resp.Diagnostics.AddError("Cannot update SNMP user", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *snmpUserResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m snmpUserModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.client.Configure(ctx, nil, []string{"no snmp-server usm-user " + m.Name.ValueString() + " v3"}); err != nil {
		resp.Diagnostics.AddError("Cannot delete SNMP user", err.Error())
	}
}

func (r *snmpUserResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}
