// Copyright (c) MathGaps
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/MathGaps/terraform-provider-googleplay/internal/play"
)

var (
	developerIDPattern = regexp.MustCompile(`^[0-9]+$`)
	// An Android application id: at least two dot-separated segments, each
	// starting with a letter.
	packageNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
	// The API's rule for a product id: lower-case letters, numbers, underscores
	// and dots, starting with a lower-case letter or number, 1 to 40 characters.
	productIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.]{0,39}$`)
	// A track identifier is one path segment of the API's URLs and half of an
	// import id.
	trackPattern = regexp.MustCompile(`^[^/\s]+$`)
	// Base plan, purchase option and offer tag ids: lower-case letters,
	// numbers and hyphens.
	rfc1034Pattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

func packageNameValidators() []validator.String {
	return []validator.String{
		stringvalidator.RegexMatches(packageNamePattern, "must be an Android package name such as com.example.app"),
	}
}

const packageNameDescription = "The package name (application id) of the app, for example `com.example.app`. " +
	"The app must already exist in Play Console: the API cannot create one."

// editQuotaDescription ends the description of every resource that works in
// the API's edits.
const editQuotaDescription = "-> **Edits count against a daily limit.** Google Play limits how many edits a " +
	"developer account may open in a day, and answers `Daily edit creation quota exceeded` once they are used " +
	"up. Every change this resource makes opens and commits an edit of its own, so each change costs one edit. " +
	"Reading costs one edit per app for a whole plan or apply, however many resources of the app it refreshes: " +
	"the reads share one edit, which is never committed and is left for Google Play to expire."

// clientFromProviderData returns the client the provider configured. It returns
// nil without a diagnostic before the provider is configured, when the
// framework calls Configure with no data.
func clientFromProviderData(providerData any, diags *diag.Diagnostics) *play.Client {
	if providerData == nil {
		return nil
	}

	client, ok := providerData.(*play.Client)
	if !ok {
		diags.AddError("Unexpected provider data",
			fmt.Sprintf("Expected *play.Client, got %T. This is a bug in the provider.", providerData))

		return nil
	}

	return client
}

// addAPIError reports a failed API call. The detail carries the response body
// Google sent, which is where the reason usually is.
func addAPIError(diags *diag.Diagnostics, summary string, err error) {
	if errors.Is(err, play.ErrNoDeveloperID) {
		diags.AddError("Missing developer account id",
			"This resource needs the Play Console developer account id. Set the provider's developer_id "+
				"attribute or the "+envDeveloperID+" environment variable to the number that follows "+
				"/developers/ in a Play Console URL.")

		return
	}

	diags.AddError(summary, play.ErrorDetail(err))
}

// settleCreate ends a create whose product, offer or option exists but a later
// step failed. Two rules of Terraform core shape it:
//
//   - an error from a create taints the object and plans its replacement
//     (maybeTainted), and replacing means creating the same id again, which
//     Google Play refuses forever -- so the failure is a warning;
//   - a create whose result differs from a known planned value is itself an
//     error ("Provider produced inconsistent result after apply") -- so the
//     state returned is the plan, every known value kept, with only its
//     unknowns (the id, an unset state) filled from what the API reported.
//
// The next refresh then reads what Google Play really holds, and the next plan
// finishes what this step did not, as an ordinary update.
func settleCreate(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse, reported any, summary string, err error) {
	known := tfsdk.State{Schema: resp.State.Schema, Raw: resp.State.Raw.Copy()}
	resp.Diagnostics.Append(known.Set(ctx, reported)...)
	if resp.Diagnostics.HasError() {
		return
	}

	settled, transformErr := tftypes.Transform(req.Plan.Raw, func(path *tftypes.AttributePath, planned tftypes.Value) (tftypes.Value, error) {
		if planned.IsKnown() {
			return planned, nil
		}
		found, _, walkErr := tftypes.WalkAttributePath(known.Raw, path)
		if value, ok := found.(tftypes.Value); walkErr == nil && ok && value.IsKnown() {
			return value, nil
		}

		return tftypes.NewValue(planned.Type(), nil), nil
	})
	if transformErr != nil {
		resp.Diagnostics.AddError("Unable to record what was created", transformErr.Error())

		return
	}
	resp.State.Raw = settled

	resp.Diagnostics.AddWarning(summary, play.ErrorDetail(err)+
		"\n\nIt was created, and is in state as configured. The next plan shows what is left to do, "+
		"and the next apply does it.")
}

// splitImportID splits an import id of exactly n non-empty slash-separated
// parts.
func splitImportID(id string, names ...string) ([]string, error) {
	parts := strings.Split(id, "/")
	if len(parts) != len(names) || slices.Contains(parts, "") {
		return nil, fmt.Errorf("Expected an import id of the form %s, got %q.", strings.Join(names, "/"), id) //nolint:staticcheck // shown verbatim as a diagnostic
	}

	return parts, nil
}

// stringsFromSet returns the elements of a set of strings, sorted so that
// requests are deterministic. A null or unknown set gives nil.
func stringsFromSet(ctx context.Context, set types.Set, diags *diag.Diagnostics) []string {
	if set.IsNull() || set.IsUnknown() {
		return nil
	}

	var values []string
	diags.Append(set.ElementsAs(ctx, &values, false)...)
	slices.Sort(values)

	return values
}

// setFromStrings builds a set of strings. An empty result is null unless the
// prior value was a known empty set, so that a configuration that omits the
// attribute and one that writes [] both see no difference.
func setFromStrings(values []string, prior types.Set) types.Set {
	if len(values) == 0 {
		if !prior.IsNull() && !prior.IsUnknown() {
			return types.SetValueMust(types.StringType, nil)
		}

		return types.SetNull(types.StringType)
	}

	return stringSetValue(values)
}

// stringSetValue builds a known set of strings.
func stringSetValue(values []string) types.Set {
	elements := make([]attr.Value, len(values))
	for i, value := range values {
		elements[i] = types.StringValue(value)
	}

	return types.SetValueMust(types.StringType, elements)
}

// stringsFromList returns the elements of a list of strings in order.
func stringsFromList(ctx context.Context, list types.List, diags *diag.Diagnostics) []string {
	if list.IsNull() || list.IsUnknown() {
		return nil
	}

	var values []string
	diags.Append(list.ElementsAs(ctx, &values, false)...)

	return values
}

// listFromStrings is setFromStrings for an ordered list.
func listFromStrings(ctx context.Context, values []string, prior types.List, diags *diag.Diagnostics) types.List {
	if len(values) == 0 {
		if !prior.IsNull() && !prior.IsUnknown() {
			return types.ListValueMust(types.StringType, nil)
		}

		return types.ListNull(types.StringType)
	}

	list, d := types.ListValueFrom(ctx, types.StringType, values)
	diags.Append(d...)

	return list
}

// stringOrNull maps the API's empty string to null.
func stringOrNull(value string) types.String {
	if value == "" {
		return types.StringNull()
	}

	return types.StringValue(value)
}

// keepEmptyMap returns a non-nil empty map when the result is empty and the
// prior value was a known empty map, and the result unchanged otherwise. A nil
// map is stored as null and an empty one as {}.
func keepEmptyMap[V any](result, prior map[string]V) map[string]V {
	if len(result) == 0 {
		if prior != nil {
			return map[string]V{}
		}

		return nil
	}

	return result
}

// sortedKeys returns the keys of a map in order, for deterministic requests.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	return keys
}

// oneOfDescription lists enum values for a description.
func oneOfDescription(values ...string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = "`" + value + "`"
	}

	return strings.Join(quoted, ", ")
}

// permissionsDiffer reports whether two permission lists hold different
// permissions, order aside.
func permissionsDiffer(asked, stored []string) bool {
	a, b := slices.Clone(asked), slices.Clone(stored)
	slices.Sort(a)
	slices.Sort(b)

	return !slices.Equal(slices.Compact(a), slices.Compact(b))
}

// permissionsDifference describes how what Google stored differs from what
// was asked for. Google expands some permissions into others when it stores
// them (CAN_ACCESS_APP becomes two newer ones, for example), and a stored set
// that is not the planned one would otherwise surface as the framework's
// "inconsistent result after apply", which names nothing.
func permissionsDifference(asked, stored []string) string {
	a, b := slices.Clone(asked), slices.Clone(stored)
	slices.Sort(a)
	slices.Sort(b)

	list := func(values []string) string {
		if len(values) == 0 {
			return "(none)"
		}

		return strings.Join(values, ", ")
	}

	var notStored, added []string
	for _, permission := range a {
		if !slices.Contains(b, permission) {
			notStored = append(notStored, permission)
		}
	}
	for _, permission := range b {
		if !slices.Contains(a, permission) {
			added = append(added, permission)
		}
	}

	return "Asked for: " + list(a) + ".\n" +
		"Google stored: " + list(b) + ".\n" +
		"Asked for and not stored: " + list(notStored) + ".\n" +
		"Stored and not asked for: " + list(added) + ".\n\n" +
		"Google Play replaces some permissions with others when it stores them. Write the permissions it " +
		"stored in the configuration, in place of the ones it did not."
}

// replacedPermission rejects or warns about a permission Google does not
// store as written.
type replacedPermission struct {
	// rejected maps a permission to what to write instead. Setting one is an
	// error.
	rejected map[string]string
	// deprecated maps a permission to a note. Setting one is a warning.
	deprecated map[string]string
}

func (v replacedPermission) Description(_ context.Context) string {
	return "rejects permissions that Google Play replaces with others when it stores them"
}

func (v replacedPermission) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v replacedPermission) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	for _, element := range req.ConfigValue.Elements() {
		value, ok := element.(types.String)
		if !ok || value.IsNull() || value.IsUnknown() {
			continue
		}

		permission := value.ValueString()
		if instead, found := v.rejected[permission]; found {
			resp.Diagnostics.AddAttributeError(req.Path, "Permission is replaced by Google Play",
				permission+" cannot be managed: "+instead)
		}
		if note, found := v.deprecated[permission]; found {
			resp.Diagnostics.AddAttributeWarning(req.Path, "Deprecated permission", permission+" is deprecated: "+note)
		}
	}
}
