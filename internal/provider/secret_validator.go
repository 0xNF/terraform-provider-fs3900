package provider

import (
	"context"
	"regexp"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// secretMatches checks a secret string, or every string of a set, against a
// pattern. Unlike stringvalidator.RegexMatches and setvalidator.ValueStringsAre
// it does not put the value in the message or in the attribute path.
type secretMatches struct {
	re  *regexp.Regexp
	msg string
}

var (
	_ validator.String = secretMatches{}
	_ validator.Set    = secretMatches{}

	// The CLI takes `?` as a request for help wherever it is typed.
	communityRE  = secretMatches{regexp.MustCompile(`^[^\s?"]+$`), "must be a single word without `?` or double quotes"}
	hexKeySecret = secretMatches{regexp.MustCompile(`^[0-9a-f]{32,64}$`), "must be lower-case hex as printed by the switch"}
	v3PasswordRE = secretMatches{regexp.MustCompile(`^[^\s?"]{8,}$`), "must be a single word of at least 8 characters, without `?` or double quotes"}
)

func (v secretMatches) Description(context.Context) string         { return v.msg }
func (v secretMatches) MarkdownDescription(context.Context) string { return v.msg }

func (v secretMatches) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if known(req.ConfigValue) && !v.re.MatchString(req.ConfigValue.ValueString()) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", "The value "+v.msg+". It is a secret, so it is not shown.")
	}
}

func (v secretMatches) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if !known(req.ConfigValue) {
		return
	}
	for _, e := range req.ConfigValue.Elements() {
		if s, ok := e.(types.String); ok && (s.IsNull() || known(s) && !v.re.MatchString(s.ValueString())) {
			resp.Diagnostics.AddAttributeError(req.Path, "Invalid value", "Every value "+v.msg+". They are secrets, so the wrong one is not shown.")
			return
		}
	}
}
