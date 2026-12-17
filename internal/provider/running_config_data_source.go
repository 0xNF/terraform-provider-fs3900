package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var _ datasource.DataSourceWithConfigure = (*runningConfigDataSource)(nil)

type runningConfigDataSource struct{ client *cli.Client }

func newRunningConfigDataSource() datasource.DataSource { return &runningConfigDataSource{} }

type runningConfigModel struct {
	Text       types.String `tfsdk:"text"`
	VLANIDs    types.List   `tfsdk:"vlan_ids"`
	Interfaces types.List   `tfsdk:"interfaces"`
}

func (d *runningConfigDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_running_config"
}

func (d *runningConfigDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "The switch's running-config.",
		Attributes: map[string]schema.Attribute{
			"text": schema.StringAttribute{
				Computed:    true,
				Sensitive:   true,
				Description: "Output of `show running-config`. Sensitive because it holds password hashes and SNMP communities.",
			},
			"vlan_ids": schema.ListAttribute{
				ElementType: types.Int64Type,
				Computed:    true,
				Description: "Ids in the VLAN database, ascending.",
			},
			"interfaces": schema.ListAttribute{
				ElementType: types.StringType,
				Computed:    true,
				Description: "Names of all interface blocks, e.g. `ethernet 1/5`, `vlan 100`.",
			},
		},
	}
}

func (d *runningConfigDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	d.client = c
}

func (d *runningConfigDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	rc, err := d.client.RunningConfig(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read running-config", err.Error())
		return
	}
	vlans, diags := types.ListValueFrom(ctx, types.Int64Type, rc.VLANIDs())
	resp.Diagnostics.Append(diags...)
	ifaces, diags := types.ListValueFrom(ctx, types.StringType, rc.InterfaceNames())
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &runningConfigModel{
		Text:       types.StringValue(rc.Raw),
		VLANIDs:    vlans,
		Interfaces: ifaces,
	})...)
}
