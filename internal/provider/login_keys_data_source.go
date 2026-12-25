package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/0xNF/terraform-provider-fs3900/libfs3900/cli"
)

var _ datasource.DataSourceWithConfigure = (*loginKeysDataSource)(nil)

type loginKeysDataSource struct{ client *cli.Client }

func newLoginKeysDataSource() datasource.DataSource { return &loginKeysDataSource{} }

type loginKeysModel struct {
	Keys []loginKeyModel `tfsdk:"keys"`
}

type loginKeyModel struct {
	Username    types.String `tfsdk:"username"`
	Type        types.String `tfsdk:"type"`
	PublicKey   types.String `tfsdk:"public_key"`
	Comment     types.String `tfsdk:"comment"`
	Fingerprint types.String `tfsdk:"fingerprint"`
}

func (d *loginKeysDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_login_keys"
}

func (d *loginKeysDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	str := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: description}
	}
	resp.Schema = schema.Schema{
		Description: "The SSH public keys that the switch's login accounts accept (`show public-key user`). " +
			"Read-only: the switch fetches new keys from a TFTP or FTP server (`copy tftp|ftp public-key`), which this provider does not do. " +
			"Use a `check` block to be told when the keys are not the expected ones. " +
			"Seen with one RSA key on one account; how the switch lists several keys of one account was not seen.",
		Attributes: map[string]schema.Attribute{
			"keys": schema.ListNestedAttribute{
				Computed:    true,
				Description: "One entry per key, in the order the switch lists them. Accounts without a key are not listed.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"username":    str("Login account that accepts the key."),
					"type":        str("Key type, e.g. `ssh-rsa`."),
					"public_key":  str("The key as type and base64 data, without its comment."),
					"comment":     str("The key's comment, or \"\"."),
					"fingerprint": str("SHA-256 fingerprint as `ssh-keygen -l` prints it, `SHA256:...`."),
				}},
			},
		},
	}
}

func (d *loginKeysDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	c, msg := clientFrom(req.ProviderData)
	if msg != "" {
		resp.Diagnostics.AddError("Provider error", msg)
	}
	d.client = c
}

func (d *loginKeysDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	keys, err := d.client.LoginKeys(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read login keys", err.Error())
		return
	}
	m := loginKeysModel{Keys: []loginKeyModel{}}
	for _, k := range keys {
		m.Keys = append(m.Keys, loginKeyModel{
			Username: types.StringValue(k.Username), Type: types.StringValue(k.Type), PublicKey: types.StringValue(k.PublicKey),
			Comment: types.StringValue(k.Comment), Fingerprint: types.StringValue(k.Fingerprint),
		})
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
