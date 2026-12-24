package provider

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// MSTP settings live in the `spanning-tree mst configuration` block, which
// only exists while the switch is in MSTP mode: outside it `region` answers
// "Failed to set name", and leaving MSTP mode discards the whole block.

const mstContext = "spanning-tree mst configuration"

// requireMSTP reports why MSTP settings cannot be written, or "".
func requireMSTP(ctx context.Context, c *cli.Client) (string, error) {
	rc, err := c.RunningConfig(ctx)
	if err != nil {
		return "", err
	}
	if !hasLine(rc, "spanning-tree mode mstp") {
		return "The switch is not in MSTP mode. Set `mode = \"mstp\"` on fs3900_spanning_tree and make this resource depend on it.", nil
	}
	return "", nil
}

// ------------------------------------------------------- mst configuration

type mstConfigurationResource struct{ client *cli.Client }

func newMSTConfigurationResource() resource.Resource { return &mstConfigurationResource{} }

var (
	_ resource.ResourceWithConfigure   = (*mstConfigurationResource)(nil)
	_ resource.ResourceWithImportState = (*mstConfigurationResource)(nil)
)

type mstConfigurationModel struct {
	ID       types.String `tfsdk:"id"`
	Region   types.String `tfsdk:"region"`
	Revision types.Int64  `tfsdk:"revision"`
}

func (r *mstConfigurationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_mst_configuration"
}

func (r *mstConfigurationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The MSTP region name and revision. Only usable while fs3900_spanning_tree has `mode = \"mstp\"`; " +
			"the switch discards these settings when it leaves MSTP mode. One per switch. Import with any id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"region": schema.StringAttribute{
				Optional: true, Computed: true,
				Default:     stringdefault.StaticString(""),
				Description: "Region name, a single word; \"\" leaves the switch's default.",
				Validators:  []validator.String{stringvalidator.RegexMatches(oneLineRE, oneLineMsg), stringvalidator.LengthAtMost(32)},
			},
			"revision": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(0),
				Description: "Revision number, 0-65535. Default 0.",
				Validators:  []validator.Int64{int64validator.Between(0, 65535)},
			},
		},
	}
}

func (r *mstConfigurationResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func (r *mstConfigurationResource) read(ctx context.Context) (region string, revision int64, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return "", 0, err
	}
	for _, l := range rc.LinesIn(mstContext) {
		if v, ok := strings.CutPrefix(l, "region "); ok {
			region = unquote(v)
		}
		if v, ok := strings.CutPrefix(l, "revision "); ok {
			revision, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return region, revision, nil
}

func (r *mstConfigurationResource) set(ctx context.Context, m *mstConfigurationModel) (string, error) {
	if why, err := requireMSTP(ctx, r.client); err != nil || why != "" {
		return why, err
	}
	region, revision, err := r.read(ctx)
	if err != nil {
		return "", err
	}
	var cmds []string
	if want := m.Region.ValueString(); want != region {
		if want == "" {
			cmds = append(cmds, "no region")
		} else {
			cmds = append(cmds, "region "+want)
		}
	}
	if want := m.Revision.ValueInt64(); want != revision {
		cmds = append(cmds, fmt.Sprintf("revision %d", want))
	}
	if err := r.client.Configure(ctx, []string{mstContext}, cmds); err != nil {
		return "", err
	}
	region, revision, err = r.read(ctx)
	if err != nil {
		return "", err
	}
	if region != m.Region.ValueString() || revision != m.Revision.ValueInt64() {
		return "", fmt.Errorf("the switch reports region %q revision %d after the change", region, revision)
	}
	m.ID = types.StringValue("mst_configuration")
	return "", nil
}

func (r *mstConfigurationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m mstConfigurationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if why, err := r.set(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot set MST configuration", err.Error())
		return
	} else if why != "" {
		resp.Diagnostics.AddError("Not in MSTP mode", why)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstConfigurationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m mstConfigurationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	region, revision, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	m.ID = types.StringValue("mst_configuration")
	m.Region, m.Revision = types.StringValue(region), types.Int64Value(revision)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstConfigurationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m mstConfigurationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if why, err := r.set(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot set MST configuration", err.Error())
		return
	} else if why != "" {
		resp.Diagnostics.AddError("Not in MSTP mode", why)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Delete puts name and revision back to their defaults if the switch is
// still in MSTP mode; outside it there is nothing left to remove.
func (r *mstConfigurationResource) Delete(ctx context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	if why, err := requireMSTP(ctx, r.client); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if why != "" {
		return
	}
	region, revision, err := r.read(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	var cmds []string
	if region != "" {
		cmds = append(cmds, "no region")
	}
	if revision != 0 {
		cmds = append(cmds, "no revision")
	}
	if err := r.client.Configure(ctx, []string{mstContext}, cmds); err != nil {
		resp.Diagnostics.AddError("Cannot reset MST configuration", err.Error())
	}
}

func (r *mstConfigurationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// ------------------------------------------------------------ mst instance

type mstInstanceResource struct{ client *cli.Client }

func newMSTInstanceResource() resource.Resource { return &mstInstanceResource{} }

var (
	_ resource.ResourceWithConfigure   = (*mstInstanceResource)(nil)
	_ resource.ResourceWithImportState = (*mstInstanceResource)(nil)
)

type mstInstanceModel struct {
	InstanceID types.Int64 `tfsdk:"instance_id"`
	VLANs      types.Set   `tfsdk:"vlans"`
	Priority   types.Int64 `tfsdk:"priority"`
}

const mstDefaultPriority = 32768

func (r *mstInstanceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_mst_instance"
}

func (r *mstInstanceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "An MSTP instance: the VLANs mapped to it and the bridge priority in it. Only usable while " +
			"fs3900_spanning_tree has `mode = \"mstp\"`; the switch discards instances when it leaves MSTP mode. " +
			"Per-port cost and priority in an instance are fs3900_mst_port. Import with the instance number.",
		Attributes: map[string]schema.Attribute{
			"instance_id": schema.Int64Attribute{
				Required:      true,
				Description:   "Instance number, 1-4094.",
				Validators:    []validator.Int64{int64validator.Between(1, 4094)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"vlans": schema.SetAttribute{
				ElementType: types.Int64Type,
				Required:    true,
				Description: "VLAN ids mapped to the instance, at least one. VLANs not mapped anywhere belong to instance 0.",
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueInt64sAre(int64validator.Between(1, 4094)),
				},
			},
			"priority": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(mstDefaultPriority),
				Description: "Bridge priority in this instance, 0-61440 in steps of 4096. Default 32768.",
				Validators:  []validator.Int64{int64validator.Between(0, 61440)},
			},
		},
	}
}

func (r *mstInstanceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

// read returns the instance's VLANs (sorted; none means it does not exist)
// and priority.
func (r *mstInstanceResource) read(ctx context.Context, id int64) ([]int, int64, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, 0, err
	}
	var vlans []int
	priority := int64(mstDefaultPriority)
	prefix := fmt.Sprintf("instance %d ", id)
	for _, l := range rc.LinesIn(mstContext) {
		rest, ok := strings.CutPrefix(l, prefix)
		if !ok {
			continue
		}
		if v, ok := strings.CutPrefix(rest, "vlan "); ok {
			ids, err := cli.ParseVLANList(v)
			if err != nil {
				return nil, 0, fmt.Errorf("cannot parse %q: %w", l, err)
			}
			vlans = append(vlans, ids...)
		}
		if v, ok := strings.CutPrefix(rest, "priority "); ok {
			priority, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	sort.Ints(vlans)
	return vlans, priority, nil
}

func (r *mstInstanceResource) apply(ctx context.Context, m *mstInstanceModel) (string, error) {
	if why, err := requireMSTP(ctx, r.client); err != nil || why != "" {
		return why, err
	}
	id := m.InstanceID.ValueInt64()
	var want64 []int64
	if d := m.VLANs.ElementsAs(ctx, &want64, false); d.HasError() {
		return "", fmt.Errorf("cannot read vlans")
	}
	want := map[int]bool{}
	for _, v := range want64 {
		want[int(v)] = true
	}
	have, priority, err := r.read(ctx, id)
	if err != nil {
		return "", err
	}
	var add, remove []int
	haveSet := map[int]bool{}
	for _, v := range have {
		haveSet[v] = true
		if !want[v] {
			remove = append(remove, v)
		}
	}
	for v := range want {
		if !haveSet[v] {
			add = append(add, v)
		}
	}
	sort.Ints(add)
	var cmds []string
	// Add first: an instance left without VLANs may disappear, and its
	// priority with it.
	if len(add) > 0 {
		cmds = append(cmds, fmt.Sprintf("instance %d vlan %s", id, cli.FormatVLANList(add)))
	}
	if len(remove) > 0 {
		cmds = append(cmds, fmt.Sprintf("no instance %d vlan %s", id, cli.FormatVLANList(remove)))
	}
	if p := m.Priority.ValueInt64(); p != priority {
		if p == mstDefaultPriority {
			cmds = append(cmds, fmt.Sprintf("no instance %d priority", id))
		} else {
			cmds = append(cmds, fmt.Sprintf("instance %d priority %d", id, p))
		}
	}
	if err := r.client.Configure(ctx, []string{mstContext}, cmds); err != nil {
		return "", err
	}
	have, priority, err = r.read(ctx, id)
	if err != nil {
		return "", err
	}
	if len(have) != len(want) || priority != m.Priority.ValueInt64() {
		return "", fmt.Errorf("the switch reports instance %d with VLANs %s and priority %d after the change", id, cli.FormatVLANList(have), priority)
	}
	for _, v := range have {
		if !want[v] {
			return "", fmt.Errorf("the switch reports instance %d with VLANs %s after the change", id, cli.FormatVLANList(have))
		}
	}
	return "", nil
}

func (r *mstInstanceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m mstInstanceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if have, _, err := r.read(ctx, m.InstanceID.ValueInt64()); err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	} else if len(have) > 0 {
		resp.Diagnostics.AddError("Instance already exists", fmt.Sprintf("MST instance %d is already configured. Import it instead.", m.InstanceID.ValueInt64()))
		return
	}
	if why, err := r.apply(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot create MST instance", err.Error())
		return
	} else if why != "" {
		resp.Diagnostics.AddError("Not in MSTP mode", why)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstInstanceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m mstInstanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	vlans, priority, err := r.read(ctx, m.InstanceID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if len(vlans) == 0 {
		resp.State.RemoveResource(ctx)
		return
	}
	ids := make([]int64, len(vlans))
	for i, v := range vlans {
		ids[i] = int64(v)
	}
	set, d := types.SetValueFrom(ctx, types.Int64Type, ids)
	resp.Diagnostics.Append(d...)
	m.VLANs, m.Priority = set, types.Int64Value(priority)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstInstanceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m mstInstanceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if why, err := r.apply(ctx, &m); err != nil {
		resp.Diagnostics.AddError("Cannot update MST instance", err.Error())
		return
	} else if why != "" {
		resp.Diagnostics.AddError("Not in MSTP mode", why)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstInstanceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m mstInstanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := m.InstanceID.ValueInt64()
	vlans, priority, err := r.read(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	if len(vlans) == 0 {
		return // gone already, e.g. because the switch left MSTP mode
	}
	var cmds []string
	if priority != mstDefaultPriority {
		cmds = append(cmds, fmt.Sprintf("no instance %d priority", id))
	}
	cmds = append(cmds, fmt.Sprintf("no instance %d vlan %s", id, cli.FormatVLANList(vlans)))
	if err := r.client.Configure(ctx, []string{mstContext}, cmds); err != nil {
		resp.Diagnostics.AddError("Cannot delete MST instance", err.Error())
		return
	}
	if left, _, err := r.read(ctx, id); err != nil || len(left) > 0 {
		resp.Diagnostics.AddError("MST instance still present", fmt.Sprintf("Instance %d still has VLANs %s (%v).", id, cli.FormatVLANList(left), err))
	}
}

func (r *mstInstanceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, err := strconv.ParseInt(req.ID, 10, 64)
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", "Expected the instance number.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("instance_id"), id)...)
}
