package provider

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

// A port's path cost and priority inside one MSTP instance: the lines
// `spanning-tree instance N path-cost C` and `... port-priority P` of its
// interface block. The switch refuses them for an instance that does not
// exist ("The MSTP 2 does not exist") and drops them with the instance.
// A cost can be set on any port, but `no ... path-cost` only works on a port
// that is a member of a VLAN mapped to the instance; elsewhere it answers
// "Failed to set MSTP cost on ethernet 1/9".

const mstCostResetRefused = "Failed to set MSTP cost"

type mstPortResource struct{ client *cli.Client }

func newMSTPortResource() resource.Resource { return &mstPortResource{} }

var (
	_ resource.ResourceWithConfigure   = (*mstPortResource)(nil)
	_ resource.ResourceWithImportState = (*mstPortResource)(nil)
)

type mstPortModel struct {
	Port         types.String `tfsdk:"port"`
	InstanceID   types.Int64  `tfsdk:"instance_id"`
	PathCost     types.Int64  `tfsdk:"path_cost"`
	PortPriority types.Int64  `tfsdk:"port_priority"`
}

const stpDefaultPortPriority = 128

func (r *mstPortResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_mst_port"
}

func (r *mstPortResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Path cost and priority of one Ethernet port inside one MSTP instance. Only usable while " +
			"fs3900_spanning_tree has `mode = \"mstp\"`, and the instance must exist (make this depend on its " +
			"fs3900_mst_instance); the switch discards these settings with the instance. In instance 0 the priority " +
			"is the same setting as `stp_port_priority` of fs3900_interface: manage it in one place only. " +
			"Destroying the resource puts both back to their defaults, except that the switch refuses to reset the " +
			"path cost of a port that is in none of the instance's VLANs: that is left in place with a warning, and goes with the instance. Import with `<port>:<instance>`, e.g. `1/9:1`.",
		Attributes: map[string]schema.Attribute{
			"port": schema.StringAttribute{
				Required:      true,
				Description:   "Ethernet port, e.g. `1/9`.",
				Validators:    []validator.String{stringvalidator.RegexMatches(portNameRE, "must look like 1/5")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"instance_id": schema.Int64Attribute{
				Required:      true,
				Description:   "Instance number, 0-4094; 0 is the common instance.",
				Validators:    []validator.Int64{int64validator.Between(0, 4094)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"path_cost": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(0),
				Description: "Path cost, 1-200000000. 0, the default, lets the switch derive it from the link speed.",
				Validators:  []validator.Int64{int64validator.Between(0, 200000000)},
			},
			"port_priority": schema.Int64Attribute{
				Optional: true, Computed: true,
				Default:     int64default.StaticInt64(stpDefaultPortPriority),
				Description: "Port priority, 0-240 in steps of 16. Default 128.",
				Validators:  []validator.Int64{int64validator.Between(0, 240)},
			},
		},
	}
}

func (r *mstPortResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func mstPortContext(port string) string { return "interface ethernet " + port }

// read returns the port's cost (0 when not set) and priority in the instance.
func (r *mstPortResource) read(ctx context.Context, port string, id int64) (cost, priority int64, err error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return 0, 0, err
	}
	priority = stpDefaultPortPriority
	prefix := fmt.Sprintf("spanning-tree instance %d ", id)
	for _, l := range rc.LinesIn(mstPortContext(port)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(l), prefix)
		if !ok {
			continue
		}
		if v, ok := strings.CutPrefix(rest, "path-cost "); ok {
			cost, _ = strconv.ParseInt(v, 10, 64)
		}
		if v, ok := strings.CutPrefix(rest, "port-priority "); ok {
			priority, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return cost, priority, nil
}

// set moves the port to the given cost and priority and checks the result.
func (r *mstPortResource) set(ctx context.Context, port string, id, wantCost, wantPriority int64) error {
	cost, priority, err := r.read(ctx, port, id)
	if err != nil {
		return err
	}
	prefix := fmt.Sprintf("spanning-tree instance %d ", id)
	var cmds []string
	if wantCost != cost {
		if wantCost == 0 {
			cmds = append(cmds, "no "+prefix+"path-cost")
		} else {
			cmds = append(cmds, fmt.Sprintf("%spath-cost %d", prefix, wantCost))
		}
	}
	if wantPriority != priority {
		if wantPriority == stpDefaultPortPriority {
			cmds = append(cmds, "no "+prefix+"port-priority")
		} else {
			cmds = append(cmds, fmt.Sprintf("%sport-priority %d", prefix, wantPriority))
		}
	}
	if err := r.client.Configure(ctx, []string{mstPortContext(port)}, cmds); err != nil {
		return err
	}
	cost, priority, err = r.read(ctx, port, id)
	if err != nil {
		return err
	}
	if cost != wantCost || priority != wantPriority {
		return fmt.Errorf("the switch reports path cost %d and priority %d for port %s in instance %d after the change", cost, priority, port, id)
	}
	return nil
}

func (r *mstPortResource) apply(ctx context.Context, m *mstPortModel, what string) (summary, detail string) {
	if why, err := requireMSTP(ctx, r.client); err != nil {
		return "Cannot read running-config", err.Error()
	} else if why != "" {
		return "Not in MSTP mode", why
	}
	if err := r.set(ctx, m.Port.ValueString(), m.InstanceID.ValueInt64(), m.PathCost.ValueInt64(), m.PortPriority.ValueInt64()); err != nil {
		if strings.Contains(err.Error(), mstCostResetRefused) {
			return "Cannot " + what + " MST port settings", err.Error() + "\n\nThe switch only resets the path cost of a port that is a member of " +
				"a VLAN mapped to the instance. Give the cost a value instead, or make the port a member first."
		}
		return "Cannot " + what + " MST port settings", err.Error()
	}
	return "", ""
}

func (r *mstPortResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m mstPortModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if s, d := r.apply(ctx, &m, "create"); s != "" {
		resp.Diagnostics.AddError(s, d)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstPortResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m mstPortModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if s, d := r.apply(ctx, &m, "update"); s != "" {
		resp.Diagnostics.AddError(s, d)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstPortResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m mstPortModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	cost, priority, err := r.read(ctx, m.Port.ValueString(), m.InstanceID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	m.PathCost, m.PortPriority = types.Int64Value(cost), types.Int64Value(priority)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *mstPortResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m mstPortModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Nothing is sent when both are at their defaults already, which is
	// also how it looks once the instance or MSTP mode is gone.
	port, id := m.Port.ValueString(), m.InstanceID.ValueInt64()
	cost, _, err := r.read(ctx, port, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	// The priority first and on its own: the cost reset can be refused.
	if err := r.set(ctx, port, id, cost, stpDefaultPortPriority); err != nil {
		resp.Diagnostics.AddError("Cannot reset MST port settings", err.Error())
		return
	}
	if err := r.set(ctx, port, id, 0, stpDefaultPortPriority); err != nil {
		if strings.Contains(err.Error(), mstCostResetRefused) {
			resp.Diagnostics.AddWarning("Path cost left in place",
				fmt.Sprintf("The switch refused to reset the path cost of port %s in instance %d (%d), which it does for a port that is "+
					"not a member of any VLAN mapped to the instance. The setting stays until the instance is removed or the switch leaves MSTP mode.", port, id, cost))
			return
		}
		resp.Diagnostics.AddError("Cannot reset MST port settings", err.Error())
	}
}

func (r *mstPortResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	port, inst, ok := strings.Cut(req.ID, ":")
	id, err := strconv.ParseInt(inst, 10, 64)
	if !ok || err != nil || !portNameRE.MatchString(port) {
		resp.Diagnostics.AddError("Invalid import id", "Expected `<port>:<instance>`, e.g. `1/9:1`.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("port"), port)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("instance_id"), id)...)
}
