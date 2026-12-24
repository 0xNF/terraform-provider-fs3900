package provider

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var (
	_ resource.ResourceWithConfigure   = (*portChannelResource)(nil)
	_ resource.ResourceWithImportState = (*portChannelResource)(nil)
)

type portChannelResource struct{ client *cli.Client }

func newPortChannelResource() resource.Resource { return &portChannelResource{} }

type portChannelModel struct {
	ID        types.String `tfsdk:"id"`
	ChannelID types.Int64  `tfsdk:"channel_id"`
	Mode      types.String `tfsdk:"mode"`
	Members   types.Set    `tfsdk:"members"`
}

// The switch's words for the two kinds of group.
var channelModeWord = map[string]string{"static": "on", "lacp": "auto"}

func (r *portChannelResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_port_channel"
}

func (r *portChannelResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A link aggregation group (port-channel) and its member ports. " +
			"VLAN and other port settings of the group go on an fs3900_interface named `port-channel N`; " +
			"the switch copies them to the members. A port that leaves the group keeps the group's VLAN settings " +
			"and loses its description. On the tested switch, static groups came up with live links; " +
			"LACP groups were created, read and removed, but no member was seen becoming active against a partner device. " +
			"Import with the port-channel number.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"channel_id": schema.Int64Attribute{
				Required:      true,
				Description:   "Port-channel number, 1-26.",
				Validators:    []validator.Int64{int64validator.Between(1, 26)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"mode": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Default:       stringdefault.StaticString("lacp"),
				Description:   "`lacp` (the default; `channel-group N mode auto`) or `static` (`mode on`). The switch does not mix the two in one group.",
				Validators:    []validator.String{stringvalidator.OneOf("static", "lacp")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"members": schema.SetAttribute{
				ElementType: types.StringType,
				Required:    true,
				Description: "Member ports, e.g. `[\"1/9\", \"1/10\"]`. An LACP group exists only while it has members, so it needs at least one.",
				Validators: []validator.Set{
					setvalidator.ValueStringsAre(stringvalidator.RegexMatches(regexp.MustCompile(`^[0-9]+/[0-9]+$`), "must look like 1/5")),
				},
			},
		},
	}
}

func (r *portChannelResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m portChannelModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Members.IsUnknown() || m.Mode.IsUnknown() {
		return
	}
	if len(m.Members.Elements()) == 0 && m.Mode.ValueString() != "static" {
		resp.Diagnostics.AddAttributeError(path.Root("members"), "An LACP group needs a member",
			"The switch creates an LACP port-channel when its first port joins and removes it when the last one leaves. "+
				"Only a static group can be empty.")
	}
}

func (r *portChannelResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// read fills m from the switch; it returns false if the group is gone.
func (r *portChannelResource) read(ctx context.Context, m *portChannelModel, diags *diag.Diagnostics) bool {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return false
	}
	id := int(m.ChannelID.ValueInt64())
	members := rc.ChannelMembers(id)
	if _, ok := rc.Interfaces[fmt.Sprintf("port-channel %d", id)]; !ok && len(members) == 0 {
		return false
	}
	// The kind of group shows only on its members. An empty group can only
	// be a static one.
	mode := "static"
	if len(members) > 0 && rc.Interfaces["ethernet "+members[0]].ChannelMode == "auto" {
		mode = "lacp"
	}
	m.ID = types.StringValue(fmt.Sprintf("port-channel %d", id))
	m.Mode = types.StringValue(mode)
	if members == nil {
		members = []string{}
	}
	set, d := types.SetValueFrom(ctx, types.StringType, members)
	diags.Append(d...)
	m.Members = set
	return true
}

// apply brings membership to what plan says and stores what the switch then
// reports in plan.
func (r *portChannelResource) apply(ctx context.Context, plan *portChannelModel, creating bool, diags *diag.Diagnostics) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		diags.AddError("Cannot read running-config", err.Error())
		return
	}
	id := int(plan.ChannelID.ValueInt64())
	name := fmt.Sprintf("port-channel %d", id)
	mode := plan.Mode.ValueString()
	var want []string
	diags.Append(plan.Members.ElementsAs(ctx, &want, false)...)
	if diags.HasError() {
		return
	}
	have := rc.ChannelMembers(id)
	_, exists := rc.Interfaces[name]

	if creating && (exists || len(have) > 0) {
		diags.AddError("Port-channel already exists",
			fmt.Sprintf("%s exists on the switch with members %v. Import it instead: tofu import <address> %d", name, have, id))
		return
	}
	wanted := map[string]bool{}
	for _, port := range want {
		wanted[port] = true
		ifc, ok := rc.Interfaces["ethernet "+port]
		if !ok {
			diags.AddAttributeError(path.Root("members"), "No such port", fmt.Sprintf("The switch has no port %s.", port))
		} else if ifc.ChannelGroup != 0 && ifc.ChannelGroup != id {
			diags.AddAttributeError(path.Root("members"), "Port is in another group",
				fmt.Sprintf("Port %s is a member of port-channel %d.", port, ifc.ChannelGroup))
		}
	}
	if diags.HasError() {
		return
	}
	current := map[string]bool{}
	for _, port := range have {
		current[port] = true
	}

	run := func(context string, cmd string) bool {
		var contexts []string
		if context != "" {
			contexts = []string{context}
		}
		if err := r.client.Configure(ctx, contexts, []string{cmd}); err != nil {
			diags.AddError("Cannot configure "+name, err.Error())
			return false
		}
		return true
	}
	ok := true
	// A static group has to exist before a port can join it; an LACP
	// group comes into being with its first member.
	if mode == "static" && !exists {
		ok = run("", "interface "+name)
	}
	// Join before leave, so that an LACP group never becomes empty (and
	// so disappears) halfway through a change of members.
	for _, port := range want {
		if ok && !current[port] {
			ok = run("interface ethernet "+port, fmt.Sprintf("channel-group %d mode %s", id, channelModeWord[mode]))
		}
	}
	for _, port := range have {
		if ok && !wanted[port] {
			ok = run("interface ethernet "+port, "no channel-group")
		}
	}
	// Record what is there now, also after a failure part-way.
	if !r.read(ctx, plan, diags) && ok {
		diags.AddError("Port-channel missing after apply", name+" is not in the running-config after configuring it.")
	}
}

func (r *portChannelResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan portChannelModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.apply(ctx, &plan, true, &resp.Diagnostics)
	if !plan.ID.IsUnknown() && !plan.ID.IsNull() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
}

func (r *portChannelResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan portChannelModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior portChannelModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	r.apply(ctx, &plan, false, &resp.Diagnostics)
	if plan.ID.IsUnknown() || plan.ID.IsNull() {
		plan = prior
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *portChannelResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m portChannelModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !r.read(ctx, &m, &resp.Diagnostics) {
		if !resp.Diagnostics.HasError() {
			resp.State.RemoveResource(ctx)
		}
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *portChannelResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m portChannelModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	id := int(m.ChannelID.ValueInt64())
	name := fmt.Sprintf("port-channel %d", id)
	for _, port := range rc.ChannelMembers(id) {
		if err := r.client.Configure(ctx, []string{"interface ethernet " + port}, []string{"no channel-group"}); err != nil {
			resp.Diagnostics.AddError("Cannot remove "+port+" from "+name, err.Error())
			return
		}
	}
	// An LACP group is gone with its last member; a static one stays.
	if rc, err = r.client.RunningConfig(ctx); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if _, ok := rc.Interfaces[name]; ok {
		if err := r.client.Configure(ctx, nil, []string{"no interface " + name}); err != nil {
			resp.Diagnostics.AddError("Cannot delete "+name, err.Error())
		}
	}
}

func (r *portChannelResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.Atoi(req.ID)
	if err != nil || id < 1 || id > 26 {
		resp.Diagnostics.AddError("Invalid import id", "Expected a port-channel number, 1-26.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("channel_id"), int64(id))...)
}
