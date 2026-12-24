package provider

import (
	"context"
	"fmt"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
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

// The switch-wide map from internal priority (PHB) to egress queue:
//
//	qos map phb-queue <queue> from <phb>...
//
// printed, with a leading space, only for priorities away from the default
// queues 2 0 1 3 4 5 6 7. `no qos map phb-queue <phb>...` resets them.
type qosQueueMapResource struct{ client *cli.Client }

func newQoSQueueMapResource() resource.Resource { return &qosQueueMapResource{} }

type qosQueueMapModel struct {
	ID     types.String `tfsdk:"id"`
	Queues types.List   `tfsdk:"queues"`
}

var defaultPHBQueues = []int64{2, 0, 1, 3, 4, 5, 6, 7}

func (r *qosQueueMapResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_qos_queue_map"
}

func (r *qosQueueMapResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The egress queue of each internal priority, for the whole switch (`qos map phb-queue`). " +
			"On the tested switch the map was changed and read back; the queueing of traffic was not measured. " +
			"A singleton: destroying it leaves the switch untouched. It changes how all traffic is queued. Import with any id.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   idDescription,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"queues": schema.ListAttribute{
				ElementType: types.Int64Type,
				Required:    true,
				Description: "Eight queue numbers (0-7), for priorities 0 to 7 in that order. The switch's default is `[2, 0, 1, 3, 4, 5, 6, 7]`.",
				Validators: []validator.List{
					listvalidator.SizeBetween(8, 8),
					listvalidator.ValueInt64sAre(int64validator.Between(0, 7)),
				},
			},
		},
	}
}

func (r *qosQueueMapResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	r.client = c
}

func (r *qosQueueMapResource) current(ctx context.Context) ([]int64, error) {
	rc, err := r.client.RunningConfig(ctx)
	if err != nil {
		return nil, err
	}
	queues := append([]int64(nil), defaultPHBQueues...)
	for _, l := range rc.LinesIn("") {
		table, entries := cli.ParseQoSMapLine(l)
		if table != "phb-queue" {
			continue
		}
		for phb, queue := range entries {
			p, err1 := strconv.Atoi(phb)
			q, err2 := strconv.ParseInt(queue, 10, 64)
			if err1 == nil && err2 == nil && p >= 0 && p < 8 {
				queues[p] = q
			}
		}
	}
	return queues, nil
}

func (r *qosQueueMapResource) write(ctx context.Context, plan *qosQueueMapModel, diags *diag.Diagnostics) {
	var want []int64
	diags.Append(plan.Queues.ElementsAs(ctx, &want, false)...)
	have, err := r.current(ctx)
	if err != nil {
		diags.AddError("Reading the running-config failed", err.Error())
	}
	if diags.HasError() {
		return
	}
	var cmds []string
	for phb := range want {
		if want[phb] != have[phb] {
			cmds = append(cmds, fmt.Sprintf("qos map phb-queue %d from %d", want[phb], phb))
		}
	}
	if len(cmds) > 0 {
		if err := r.client.Configure(ctx, nil, cmds); err != nil {
			diags.AddError("Setting the queue map failed", err.Error())
			return
		}
	}
	r.read(ctx, plan, diags)
}

func (r *qosQueueMapResource) read(ctx context.Context, m *qosQueueMapModel, diags *diag.Diagnostics) {
	queues, err := r.current(ctx)
	if err != nil {
		diags.AddError("Reading the running-config failed", err.Error())
		return
	}
	v, d := types.ListValueFrom(ctx, types.Int64Type, queues)
	diags.Append(d...)
	m.ID, m.Queues = types.StringValue("qos_queue_map"), v
}

func (r *qosQueueMapResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan qosQueueMapModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
}

func (r *qosQueueMapResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m qosQueueMapModel
	r.read(ctx, &m, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	}
}

func (r *qosQueueMapResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan qosQueueMapModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &plan, &resp.Diagnostics)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
}

// Delete only forgets the map, like the other singletons.
func (r *qosQueueMapResource) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {
}

func (r *qosQueueMapResource) ImportState(ctx context.Context, _ resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), "qos_queue_map")...)
}
