package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// snmpCommunitiesResource manages the full set of communities. It is not a
// globalSettings table: both sets are lines of the same prefix, and moving a
// community between them must not remove what the other set just added.
type snmpCommunitiesResource struct{ client *cli.Client }

func newSNMPCommunitiesResource() resource.Resource { return &snmpCommunitiesResource{} }

var (
	_ resource.ResourceWithConfigure      = (*snmpCommunitiesResource)(nil)
	_ resource.ResourceWithImportState    = (*snmpCommunitiesResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*snmpCommunitiesResource)(nil)
	_ resource.ResourceWithValidateConfig = (*snmpCommunitiesResource)(nil)
)

type snmpCommunitiesModel struct {
	ID             types.String `tfsdk:"id"`
	ReadOnly       types.Set    `tfsdk:"read_only"`
	ReadWrite      types.Set    `tfsdk:"read_write"`
	ReadOnlyCount  types.Int64  `tfsdk:"read_only_count"`
	ReadWriteCount types.Int64  `tfsdk:"read_write_count"`
}

func (r *snmpCommunitiesResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snmp_communities"
}

func (r *snmpCommunitiesResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	set := func(access string) schema.SetAttribute {
		return schema.SetAttribute{
			ElementType: types.StringType,
			Optional:    true, Computed: true, Sensitive: true,
			Description: "All " + access + " community strings, managed exactly: communities are added and removed to match, " +
				"and `[]` means there are none.",
			Validators: []validator.Set{communityRE},
		}
	}
	count := func(access string) schema.Int64Attribute {
		return schema.Int64Attribute{
			Computed:    true,
			Description: "How many " + access + " communities there are. Shows in a plan what the hidden strings cannot.",
		}
	}
	resp.Schema = schema.Schema{
		Description: "All SNMP v1/v2c communities of the switch (`snmp-server community`) as one setting, so that one nobody declared " +
			"shows up in the plan and is removed. Set both arguments to `[]` for a switch without communities. " +
			"There is one of these per switch; do not combine it with `fs3900_snmp_community`, which manages a single community. " +
			"An argument that is not set is not managed; its current value is only read. The switch stores and prints community " +
			"strings in clear text, and they are in the OpenTofu state. Destroying the resource leaves the switch unchanged. Import with any id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"read_only":        set("read-only"),
			"read_write":       set("read/write"),
			"read_only_count":  count("read-only"),
			"read_write_count": count("read/write"),
		},
	}
}

func (r *snmpCommunitiesResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.client = configureClient(req, resp)
}

// setStrings returns the known strings of a set and whether that is all.
func setStrings(s types.Set) (vals map[string]bool, complete bool) {
	vals, complete = map[string]bool{}, known(s)
	for _, e := range s.Elements() {
		if v, ok := e.(types.String); ok && known(v) {
			vals[v.ValueString()] = true
		} else {
			complete = false
		}
	}
	return vals, complete
}

func setOf(ctx context.Context, vals map[string]bool, diags *diag.Diagnostics) types.Set {
	list := make([]string, 0, len(vals))
	for v := range vals {
		list = append(list, v)
	}
	sort.Strings(list)
	s, d := types.SetValueFrom(ctx, types.StringType, list)
	diags.Append(d...)
	return s
}

func (r *snmpCommunitiesResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m snmpCommunitiesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	ro, _ := setStrings(m.ReadOnly)
	rw, _ := setStrings(m.ReadWrite)
	for v := range ro {
		if rw[v] {
			resp.Diagnostics.AddAttributeError(path.Root("read_write"), "Community listed twice",
				"A community is in both read_only and read_write; the switch gives each one access level.")
			return
		}
	}
}

// ModifyPlan fills in the counts, and what an argument that is not set will
// read as: its current value, less what the other argument takes over.
func (r *snmpCommunitiesResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var config, plan, state snmpCommunitiesModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	exists := !req.State.Raw.IsNull()
	if exists {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	rest := func(config, current, other types.Set) types.Set {
		if !config.IsNull() {
			return config
		}
		taken, complete := setStrings(other)
		if !exists || !complete && !other.IsNull() {
			return types.SetUnknown(types.StringType)
		}
		have, _ := setStrings(current)
		for v := range taken {
			delete(have, v)
		}
		return setOf(ctx, have, &resp.Diagnostics)
	}
	count := func(s types.Set) types.Int64 {
		if vals, complete := setStrings(s); complete {
			return types.Int64Value(int64(len(vals)))
		}
		return types.Int64Unknown()
	}
	plan.ReadOnly = rest(config.ReadOnly, state.ReadOnly, config.ReadWrite)
	plan.ReadWrite = rest(config.ReadWrite, state.ReadWrite, config.ReadOnly)
	plan.ReadOnlyCount, plan.ReadWriteCount = count(plan.ReadOnly), count(plan.ReadWrite)
	resp.Diagnostics.Append(resp.Plan.Set(ctx, &plan)...)
}

// current returns the access level of every community on the switch.
func (r *snmpCommunitiesResource) current(ctx context.Context) (map[string]string, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, v := range valuesOf(rc, communityPrefix) {
		name, access, _ := strings.Cut(v, " ")
		if access != "rw" {
			access = "ro"
		}
		out[name] = access
	}
	return out, nil
}

func (r *snmpCommunitiesResource) read(ctx context.Context, m *snmpCommunitiesModel, diags *diag.Diagnostics) {
	cur, err := r.current(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	ro, rw := map[string]bool{}, map[string]bool{}
	for name, access := range cur {
		if access == "rw" {
			rw[name] = true
		} else {
			ro[name] = true
		}
	}
	m.ID = types.StringValue("snmp_communities")
	m.ReadOnly, m.ReadWrite = setOf(ctx, ro, diags), setOf(ctx, rw, diags)
	m.ReadOnlyCount, m.ReadWriteCount = types.Int64Value(int64(len(ro))), types.Int64Value(int64(len(rw)))
}

// communityCommands returns the commands that turn the communities in cur
// into want. Communities whose access is not managed stay unless want has them.
func communityCommands(cur, want map[string]string, managed map[string]bool) []string {
	var remove, add []string
	for name, access := range cur {
		if want[name] == "" && managed[access] {
			remove = append(remove, fmt.Sprintf("no %s %s", communityPrefix, name))
		}
	}
	for name, access := range want {
		if cur[name] != access {
			// Over an existing community this changes its access.
			add = append(add, fmt.Sprintf("%s %s %s", communityPrefix, name, access))
		}
	}
	sort.Strings(remove)
	sort.Strings(add)
	return append(remove, add...)
}

func (r *snmpCommunitiesResource) apply(ctx context.Context, plan snmpCommunitiesModel, config snmpCommunitiesModel, diags *diag.Diagnostics) (snmpCommunitiesModel, bool) {
	cur, err := r.current(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return plan, false
	}
	want, managed := map[string]string{}, map[string]bool{}
	for access, s := range map[string][2]types.Set{"ro": {config.ReadOnly, plan.ReadOnly}, "rw": {config.ReadWrite, plan.ReadWrite}} {
		if s[0].IsNull() {
			continue
		}
		managed[access] = true
		vals, _ := setStrings(s[1])
		for v := range vals {
			if want[v] != "" {
				diags.AddError("Community listed twice", "A community is in both read_only and read_write; the switch gives each one access level.")
				return plan, false
			}
			want[v] = access
		}
	}
	if err := r.client.Configure(ctx, nil, communityCommands(cur, want, managed)); err != nil {
		diags.AddError("Cannot configure SNMP communities", err.Error())
		// Fall through and record what the switch has now.
	}
	r.read(ctx, &plan, diags)
	return plan, true
}

func (r *snmpCommunitiesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan, config snmpCommunitiesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m, ok := r.apply(ctx, plan, config, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *snmpCommunitiesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, config snmpCommunitiesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m, ok := r.apply(ctx, plan, config, &resp.Diagnostics); ok {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *snmpCommunitiesResource) Read(ctx context.Context, _ resource.ReadRequest, resp *resource.ReadResponse) {
	var m snmpCommunitiesModel
	r.read(ctx, &m, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

// Delete forgets the communities; the switch keeps them.
func (r *snmpCommunitiesResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
}

func (r *snmpCommunitiesResource) ImportState(ctx context.Context, _ resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), "snmp_communities")...)
}
