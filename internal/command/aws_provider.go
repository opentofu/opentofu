// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package command

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/zclconf/go-cty/cty"
	ctyjson "github.com/zclconf/go-cty/cty/json"

	"github.com/opentofu/opentofu/internal/configs/configschema"
	"github.com/opentofu/opentofu/internal/providers"
	"github.com/opentofu/opentofu/internal/tfdiags"
)

const (
	s3BucketResourceType       = "aws_s3_bucket"
	s3BucketPolicyResourceType = "aws_s3_bucket_policy"

	callerIdentityDataSourceType    = "aws_caller_identity"
	partitionDataSourceType         = "aws_partition"
	iamPolicyDocumentDataSourceType = "aws_iam_policy_document"
)

// awsProvider is a minimal, hand-written provider backed by real
// github.com/aws/aws-sdk-go-v2 calls. It is not HashiCorp's
// terraform-provider-aws: that provider's implementation lives under its
// own internal/ package, which Go's internal-import rule makes impossible
// to import from another module's code.
//
// It supports exactly what TerraConstructs's fixed demo stack (see
// aws-cdk/.agents/playground/aws-extension/src/cdktnTool.ts) needs: the
// aws_s3_bucket/aws_s3_bucket_policy resources (bucket creation/deletion,
// policy attachment), and the aws_caller_identity/aws_partition/
// aws_iam_policy_document data sources that stack's generated config
// reads from. aws_iam_policy_document in particular does no AWS API call
// at all - like the real provider, it's pure local rendering of its
// statement blocks into a JSON policy document.
type awsProvider struct {
	s3Client  *s3.Client
	stsClient *sts.Client
}

func newAWSProvider() providers.Interface {
	return &awsProvider{}
}

func (p *awsProvider) s3BucketSchema() *configschema.Block {
	return &configschema.Block{
		Attributes: map[string]*configschema.Attribute{
			"id": {
				Type:     cty.String,
				Computed: true,
			},
			// Mutually exclusive in the real provider: set one, the other
			// stays null. bucket_prefix (plus a random suffix) is how this
			// demo stack names its bucket - see create() below.
			"bucket": {
				Type:     cty.String,
				Optional: true,
				Computed: true,
			},
			"bucket_prefix": {
				Type:     cty.String,
				Optional: true,
			},
			"arn": {
				Type:     cty.String,
				Computed: true,
			},
			"force_destroy": {
				Type:     cty.Bool,
				Optional: true,
			},
			"tags": {
				Type:     cty.Map(cty.String),
				Optional: true,
			},
		},
	}
}

func (p *awsProvider) s3BucketPolicySchema() *configschema.Block {
	return &configschema.Block{
		Attributes: map[string]*configschema.Attribute{
			"id": {
				Type:     cty.String,
				Computed: true,
			},
			"bucket": {
				Type:     cty.String,
				Required: true,
			},
			"policy": {
				Type:     cty.String,
				Required: true,
			},
		},
	}
}

func (p *awsProvider) callerIdentitySchema() *configschema.Block {
	return &configschema.Block{
		Attributes: map[string]*configschema.Attribute{
			"id":         {Type: cty.String, Computed: true},
			"account_id": {Type: cty.String, Computed: true},
			"arn":        {Type: cty.String, Computed: true},
			"user_id":    {Type: cty.String, Computed: true},
		},
	}
}

func (p *awsProvider) partitionSchema() *configschema.Block {
	return &configschema.Block{
		Attributes: map[string]*configschema.Attribute{
			"id":                 {Type: cty.String, Computed: true},
			"partition":          {Type: cty.String, Computed: true},
			"dns_suffix":         {Type: cty.String, Computed: true},
			"reverse_dns_prefix": {Type: cty.String, Computed: true},
		},
	}
}

// iamPolicyStatementObject is this provider's minimal subset of the real
// provider's aws_iam_policy_document statement block: sid/effect/actions/
// resources/principals/condition - everything deploy.mjs's own
// renderIamStatement/resolveRefs hand-rolled in JS before there was a real
// tofu lifecycle to drive instead.
func iamPolicyStatementObject() *configschema.Object {
	return &configschema.Object{
		Nesting: configschema.NestingList,
		Attributes: map[string]*configschema.Attribute{
			"sid":       {Type: cty.String, Optional: true},
			"effect":    {Type: cty.String, Optional: true},
			"actions":   {Type: cty.List(cty.String), Optional: true},
			"resources": {Type: cty.List(cty.String), Optional: true},
			"principals": {
				Optional: true,
				NestedType: &configschema.Object{
					Nesting: configschema.NestingList,
					Attributes: map[string]*configschema.Attribute{
						"type":        {Type: cty.String, Required: true},
						"identifiers": {Type: cty.List(cty.String), Required: true},
					},
				},
			},
			"condition": {
				Optional: true,
				NestedType: &configschema.Object{
					Nesting: configschema.NestingList,
					Attributes: map[string]*configschema.Attribute{
						"test":     {Type: cty.String, Required: true},
						"variable": {Type: cty.String, Required: true},
						"values":   {Type: cty.List(cty.String), Required: true},
					},
				},
			},
		},
	}
}

func (p *awsProvider) iamPolicyDocumentSchema() *configschema.Block {
	return &configschema.Block{
		Attributes: map[string]*configschema.Attribute{
			"id":      {Type: cty.String, Computed: true},
			"json":    {Type: cty.String, Computed: true},
			"version": {Type: cty.String, Optional: true},
			"statement": {
				Optional:   true,
				NestedType: iamPolicyStatementObject(),
			},
		},
	}
}

func (p *awsProvider) GetProviderSchema(context.Context) providers.GetProviderSchemaResponse {
	return providers.GetProviderSchemaResponse{
		Provider: providers.Schema{
			Block: &configschema.Block{
				Attributes: map[string]*configschema.Attribute{
					"region": {
						Type:     cty.String,
						Optional: true,
					},
				},
			},
		},
		ResourceTypes: map[string]providers.Schema{
			s3BucketResourceType:       {Block: p.s3BucketSchema()},
			s3BucketPolicyResourceType: {Block: p.s3BucketPolicySchema()},
		},
		DataSources: map[string]providers.Schema{
			callerIdentityDataSourceType:    {Block: p.callerIdentitySchema()},
			partitionDataSourceType:         {Block: p.partitionSchema()},
			iamPolicyDocumentDataSourceType: {Block: p.iamPolicyDocumentSchema()},
		},
		EphemeralResources: map[string]providers.Schema{},
	}
}

func (p *awsProvider) resourceSchema(typeName string) *configschema.Block {
	switch typeName {
	case s3BucketPolicyResourceType:
		return p.s3BucketPolicySchema()
	default:
		return p.s3BucketSchema()
	}
}

func (p *awsProvider) ValidateProviderConfig(_ context.Context, r providers.ValidateProviderConfigRequest) providers.ValidateProviderConfigResponse {
	return providers.ValidateProviderConfigResponse{PreparedConfig: r.Config}
}

func (p *awsProvider) ValidateResourceConfig(_ context.Context, r providers.ValidateResourceConfigRequest) providers.ValidateResourceConfigResponse {
	var resp providers.ValidateResourceConfigResponse
	if r.TypeName != s3BucketResourceType && r.TypeName != s3BucketPolicyResourceType {
		resp.Diagnostics = resp.Diagnostics.Append(fmt.Errorf("unsupported resource type %q", r.TypeName))
	}
	return resp
}

func (p *awsProvider) ValidateDataResourceConfig(context.Context, providers.ValidateDataResourceConfigRequest) providers.ValidateDataResourceConfigResponse {
	return providers.ValidateDataResourceConfigResponse{}
}

func (p *awsProvider) ValidateEphemeralConfig(context.Context, providers.ValidateEphemeralConfigRequest) providers.ValidateEphemeralConfigResponse {
	return providers.ValidateEphemeralConfigResponse{}
}

func (p *awsProvider) UpgradeResourceState(_ context.Context, r providers.UpgradeResourceStateRequest) providers.UpgradeResourceStateResponse {
	var resp providers.UpgradeResourceStateResponse

	val, err := ctyjson.Unmarshal(r.RawStateJSON, p.resourceSchema(r.TypeName).ImpliedType())
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}
	resp.UpgradedState = val
	return resp
}

func (p *awsProvider) UpgradeResourceIdentity(context.Context, providers.UpgradeResourceIdentityRequest) providers.UpgradeResourceIdentityResponse {
	return providers.UpgradeResourceIdentityResponse{}
}

func (p *awsProvider) MoveResourceState(context.Context, providers.MoveResourceStateRequest) providers.MoveResourceStateResponse {
	return providers.MoveResourceStateResponse{}
}

func (p *awsProvider) CallFunction(context.Context, providers.CallFunctionRequest) providers.CallFunctionResponse {
	return providers.CallFunctionResponse{}
}

func (p *awsProvider) GetFunctions(context.Context) providers.GetFunctionsResponse {
	return providers.GetFunctionsResponse{}
}

func (p *awsProvider) ConfigureProvider(ctx context.Context, r providers.ConfigureProviderRequest) providers.ConfigureProviderResponse {
	var resp providers.ConfigureProviderResponse

	var optFns []func(*awsconfig.LoadOptions) error
	if region := r.Config.GetAttr("region"); !region.IsNull() {
		optFns = append(optFns, awsconfig.WithRegion(region.AsString()))
	}

	cfg, err := awsconfig.LoadDefaultConfig(ctx, optFns...)
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	// The SDK's default retry/backoff logic deadlocks the component's async
	// scheduler (same bug class as os/signal.Notify, see
	// agents/wasip3-signal-bug.md); disable it for every client.
	// net/http (and therefore the SDK's default transport) can't make
	// outbound TCP connections under this build at all; route through
	// wasi:http instead when running as the async component.
	httpClient := awsHTTPClient()

	p.s3Client = s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.Retryer = aws.NopRetryer{}
		// Virtual-hosted-style requests (the SDK's default) address each
		// bucket as its own subdomain (bucket.emulator.local.invalid),
		// which the playground emulator's fetch patch - scoped to one
		// fixed origin - can't intercept. Path-style keeps every request
		// on the one origin it does intercept.
		o.UsePathStyle = true
		if httpClient != nil {
			o.HTTPClient = httpClient
		}
	})
	p.stsClient = sts.NewFromConfig(cfg, func(o *sts.Options) {
		o.Retryer = aws.NopRetryer{}
		if httpClient != nil {
			o.HTTPClient = httpClient
		}
	})
	return resp
}

func (p *awsProvider) ReadResource(ctx context.Context, r providers.ReadResourceRequest) providers.ReadResourceResponse {
	var resp providers.ReadResourceResponse

	if r.PriorState.IsNull() {
		resp.NewState = r.PriorState
		return resp
	}

	if r.TypeName == s3BucketPolicyResourceType {
		bucket := r.PriorState.GetAttr("bucket").AsString()
		out, err := p.s3Client.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
		if isNotFound(err) {
			resp.NewState = cty.NullVal(r.PriorState.Type())
			return resp
		}
		if err != nil {
			resp.Diagnostics = resp.Diagnostics.Append(err)
			resp.NewState = r.PriorState
			return resp
		}
		newState, err := cty.Transform(r.PriorState, func(path cty.Path, v cty.Value) (cty.Value, error) {
			if len(path) == 1 && path[0] == (cty.GetAttrStep{Name: "policy"}) && out.Policy != nil {
				return cty.StringVal(*out.Policy), nil
			}
			return v, nil
		})
		if err != nil {
			resp.Diagnostics = resp.Diagnostics.Append(err)
			return resp
		}
		resp.NewState = newState
		return resp
	}

	bucket := r.PriorState.GetAttr("bucket").AsString()
	_, err := p.s3Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	if isNotFound(err) {
		resp.NewState = cty.NullVal(r.PriorState.Type())
		return resp
	}
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		resp.NewState = r.PriorState
		return resp
	}

	resp.NewState = r.PriorState
	return resp
}

func (p *awsProvider) PlanResourceChange(_ context.Context, r providers.PlanResourceChangeRequest) providers.PlanResourceChangeResponse {
	var resp providers.PlanResourceChangeResponse

	if r.ProposedNewState.IsNull() {
		// Destroy plan.
		resp.PlannedState = r.ProposedNewState
		resp.PlannedPrivate = r.PriorPrivate
		return resp
	}

	schema := p.resourceSchema(r.TypeName)
	val, err := cty.Transform(r.ProposedNewState, func(path cty.Path, v cty.Value) (cty.Value, error) {
		attr := schema.AttributeByPath(path)
		if attr == nil || !attr.Computed || !v.IsNull() {
			return v, nil
		}
		return cty.UnknownVal(v.Type()), nil
	})
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	resp.PlannedState = val
	resp.PlannedPrivate = r.PriorPrivate
	return resp
}

func (p *awsProvider) ApplyResourceChange(ctx context.Context, r providers.ApplyResourceChangeRequest) providers.ApplyResourceChangeResponse {
	var resp providers.ApplyResourceChangeResponse

	switch {
	case r.PlannedState.IsNull():
		resp = p.destroy(ctx, r.TypeName, r.PriorState)
	case r.PriorState.IsNull():
		resp = p.create(ctx, r.TypeName, r.PlannedState)
	case r.TypeName == s3BucketPolicyResourceType:
		resp = p.updateBucketPolicy(ctx, r.PlannedState)
	default:
		// bucket name changes require replacement (handled by core via the
		// schema), so the only in-place updates possible are tags and
		// force_destroy, which don't need any AWS API call.
		resp.NewState = r.PlannedState
	}
	return resp
}

func (p *awsProvider) create(ctx context.Context, typeName string, planned cty.Value) providers.ApplyResourceChangeResponse {
	if typeName == s3BucketPolicyResourceType {
		return p.updateBucketPolicy(ctx, planned)
	}

	var resp providers.ApplyResourceChangeResponse

	bucket, err := resolveBucketName(planned)
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}
	_, err = p.s3Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	newState, err := cty.Transform(planned, func(path cty.Path, v cty.Value) (cty.Value, error) {
		switch {
		case len(path) == 1 && path[0] == (cty.GetAttrStep{Name: "bucket"}):
			return cty.StringVal(bucket), nil
		case len(path) == 1 && path[0] == (cty.GetAttrStep{Name: "id"}):
			return cty.StringVal(bucket), nil
		case len(path) == 1 && path[0] == (cty.GetAttrStep{Name: "arn"}):
			return cty.StringVal(fmt.Sprintf("arn:aws:s3:::%s", bucket)), nil
		default:
			return v, nil
		}
	})
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	resp.NewState = newState
	return resp
}

// resolveBucketName mirrors the real provider's aws_s3_bucket: bucket and
// bucket_prefix are mutually exclusive, and bucket_prefix gets a random
// suffix appended (AWS does this server-side for a real bucket_prefix
// request; this provider has to do it itself, the same way deploy.mjs did
// by hand before there was a real tofu lifecycle to drive).
func resolveBucketName(planned cty.Value) (string, error) {
	// A computed, unset "bucket" is Unknown (not Null) once planned - only
	// a concrete, known value means the config actually set it.
	if bucket := planned.GetAttr("bucket"); bucket.IsKnown() && !bucket.IsNull() {
		return bucket.AsString(), nil
	}
	prefix := planned.GetAttr("bucket_prefix")
	if prefix.IsNull() {
		return "", errors.New("one of bucket or bucket_prefix is required")
	}
	return prefix.AsString() + randomBucketSuffix(), nil
}

func (p *awsProvider) updateBucketPolicy(ctx context.Context, planned cty.Value) providers.ApplyResourceChangeResponse {
	var resp providers.ApplyResourceChangeResponse

	bucket := planned.GetAttr("bucket").AsString()
	policy := planned.GetAttr("policy").AsString()
	_, err := p.s3Client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{
		Bucket: aws.String(bucket),
		Policy: aws.String(policy),
	})
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	newState, err := cty.Transform(planned, func(path cty.Path, v cty.Value) (cty.Value, error) {
		if len(path) == 1 && path[0] == (cty.GetAttrStep{Name: "id"}) {
			return cty.StringVal(bucket), nil
		}
		return v, nil
	})
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}
	resp.NewState = newState
	return resp
}

func (p *awsProvider) destroy(ctx context.Context, typeName string, prior cty.Value) providers.ApplyResourceChangeResponse {
	var resp providers.ApplyResourceChangeResponse

	if typeName == s3BucketPolicyResourceType {
		bucket := prior.GetAttr("bucket").AsString()
		_, err := p.s3Client.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{Bucket: aws.String(bucket)})
		if err != nil && !isNotFound(err) {
			resp.Diagnostics = resp.Diagnostics.Append(err)
			resp.NewState = prior
			return resp
		}
		resp.NewState = cty.NullVal(prior.Type())
		return resp
	}

	bucket := prior.GetAttr("bucket").AsString()
	forceDestroy := prior.GetAttr("force_destroy")

	if !forceDestroy.IsNull() && forceDestroy.True() {
		if err := p.emptyBucket(ctx, bucket); err != nil {
			resp.Diagnostics = resp.Diagnostics.Append(fmt.Errorf("emptying bucket %q before deletion: %w", bucket, err))
			resp.NewState = prior
			return resp
		}
	}

	_, err := p.s3Client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String(bucket)})
	if err != nil && !isNotFound(err) {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		resp.NewState = prior
		return resp
	}

	resp.NewState = cty.NullVal(prior.Type())
	return resp
}

func (p *awsProvider) emptyBucket(ctx context.Context, bucket string) error {
	paginator := s3.NewListObjectsV2Paginator(p.s3Client, &s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			_, err := p.s3Client.DeleteObject(ctx, &s3.DeleteObjectInput{
				Bucket: aws.String(bucket),
				Key:    obj.Key,
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *awsProvider) ImportResourceState(context.Context, providers.ImportResourceStateRequest) providers.ImportResourceStateResponse {
	return providers.ImportResourceStateResponse{
		Diagnostics: tfdiags.Diagnostics{}.Append(errors.New("import is not supported by this provider")),
	}
}

func (p *awsProvider) ReadDataSource(ctx context.Context, r providers.ReadDataSourceRequest) providers.ReadDataSourceResponse {
	switch r.TypeName {
	case callerIdentityDataSourceType:
		return p.readCallerIdentity(ctx, r.Config)
	case partitionDataSourceType:
		return p.readPartition(r.Config)
	case iamPolicyDocumentDataSourceType:
		return p.readIAMPolicyDocument(r.Config)
	default:
		var resp providers.ReadDataSourceResponse
		resp.Diagnostics = resp.Diagnostics.Append(fmt.Errorf("unsupported data source %q", r.TypeName))
		return resp
	}
}

func (p *awsProvider) readCallerIdentity(ctx context.Context, config cty.Value) providers.ReadDataSourceResponse {
	var resp providers.ReadDataSourceResponse

	out, err := p.stsClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	accountID := aws.ToString(out.Account)
	resp.State = cty.ObjectVal(map[string]cty.Value{
		"id":         cty.StringVal(accountID),
		"account_id": cty.StringVal(accountID),
		"arn":        cty.StringVal(aws.ToString(out.Arn)),
		"user_id":    cty.StringVal(aws.ToString(out.UserId)),
	})
	return resp
}

// readPartition returns the same constant values the real provider does
// for any standard (non-China, non-GovCloud) region - this demo stack
// only ever configures us-east-1.
func (p *awsProvider) readPartition(config cty.Value) providers.ReadDataSourceResponse {
	return providers.ReadDataSourceResponse{
		State: cty.ObjectVal(map[string]cty.Value{
			"id":                 cty.StringVal("aws"),
			"partition":          cty.StringVal("aws"),
			"dns_suffix":         cty.StringVal("amazonaws.com"),
			"reverse_dns_prefix": cty.StringVal("com.amazonaws"),
		}),
	}
}

// readIAMPolicyDocument renders this data source's `statement` blocks into
// an AWS IAM policy JSON document - no AWS API call, same as the real
// provider. Mirrors deploy.mjs's renderIamStatement/resolveRefs exactly,
// now that this provider (not hand-signed requests) is what the policy
// actually gets attached through.
func (p *awsProvider) readIAMPolicyDocument(config cty.Value) providers.ReadDataSourceResponse {
	var resp providers.ReadDataSourceResponse

	version := "2012-10-17"
	if v := config.GetAttr("version"); !v.IsNull() {
		version = v.AsString()
	}

	statements := []map[string]any{}
	statementsVal := config.GetAttr("statement")
	if !statementsVal.IsNull() {
		for _, stmt := range statementsVal.AsValueSlice() {
			rendered, err := renderIAMStatement(stmt)
			if err != nil {
				resp.Diagnostics = resp.Diagnostics.Append(err)
				return resp
			}
			statements = append(statements, rendered)
		}
	}

	doc := map[string]any{"Version": version, "Statement": statements}
	encoded, err := json.Marshal(doc)
	if err != nil {
		resp.Diagnostics = resp.Diagnostics.Append(err)
		return resp
	}

	resp.State = cty.ObjectVal(map[string]cty.Value{
		"id":        cty.StringVal(fmt.Sprintf("%d", hashPolicyDocument(encoded))),
		"json":      cty.StringVal(string(encoded)),
		"version":   cty.StringVal(version),
		"statement": statementsVal,
	})
	return resp
}

func renderIAMStatement(stmt cty.Value) (map[string]any, error) {
	rendered := map[string]any{"Effect": "Allow"}
	if effect := stmt.GetAttr("effect"); !effect.IsNull() {
		rendered["Effect"] = effect.AsString()
	}

	actions, err := stringList(stmt.GetAttr("actions"))
	if err != nil {
		return nil, err
	}
	rendered["Action"] = foldSingleton(actions)

	resources, err := stringList(stmt.GetAttr("resources"))
	if err != nil {
		return nil, err
	}
	rendered["Resource"] = foldSingleton(resources)

	if principalsVal := stmt.GetAttr("principals"); !principalsVal.IsNull() {
		principal := map[string]any{}
		for _, p := range principalsVal.AsValueSlice() {
			identifiers, err := stringList(p.GetAttr("identifiers"))
			if err != nil {
				return nil, err
			}
			principal[p.GetAttr("type").AsString()] = foldSingleton(identifiers)
		}
		if aws, ok := principal["AWS"].(string); ok && len(principal) == 1 && aws == "*" {
			rendered["Principal"] = "*"
		} else {
			rendered["Principal"] = principal
		}
	}

	if conditionVal := stmt.GetAttr("condition"); !conditionVal.IsNull() {
		condition := map[string]map[string]any{}
		for _, c := range conditionVal.AsValueSlice() {
			values, err := stringList(c.GetAttr("values"))
			if err != nil {
				return nil, err
			}
			test := c.GetAttr("test").AsString()
			if condition[test] == nil {
				condition[test] = map[string]any{}
			}
			condition[test][c.GetAttr("variable").AsString()] = foldSingleton(values)
		}
		rendered["Condition"] = condition
	}

	return rendered, nil
}

func stringList(v cty.Value) ([]string, error) {
	if v.IsNull() {
		return nil, nil
	}
	out := make([]string, 0, v.LengthInt())
	for _, item := range v.AsValueSlice() {
		out = append(out, item.AsString())
	}
	return out, nil
}

// foldSingleton matches the real provider's rendering: a single-element
// list collapses to a bare string rather than a one-element JSON array.
func foldSingleton(values []string) any {
	if len(values) == 1 {
		return values[0]
	}
	return values
}

func hashPolicyDocument(encoded []byte) uint32 {
	var h uint32 = 2166136261
	for _, b := range encoded {
		h ^= uint32(b)
		h *= 16777619
	}
	return h
}

func randomBucketSuffix() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, 12)
	if _, err := cryptorand.Read(buf); err != nil {
		// Extremely unlikely (and harmless if it ever happens: just a
		// less-random suffix), so this isn't worth failing bucket creation
		// over.
		for i := range buf {
			buf[i] = byte(i)
		}
	}
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf)
}

func (p *awsProvider) OpenEphemeralResource(context.Context, providers.OpenEphemeralResourceRequest) providers.OpenEphemeralResourceResponse {
	return providers.OpenEphemeralResourceResponse{}
}

func (p *awsProvider) RenewEphemeralResource(context.Context, providers.RenewEphemeralResourceRequest) providers.RenewEphemeralResourceResponse {
	return providers.RenewEphemeralResourceResponse{}
}

func (p *awsProvider) CloseEphemeralResource(context.Context, providers.CloseEphemeralResourceRequest) providers.CloseEphemeralResourceResponse {
	return providers.CloseEphemeralResourceResponse{}
}

func (p *awsProvider) Close(context.Context) error {
	return nil
}

func (p *awsProvider) Stop(context.Context) error {
	return nil
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	var notFound *s3types.NotFound
	if errors.As(err, &notFound) {
		return true
	}
	var respErr *smithyhttp.ResponseError
	return errors.As(err, &respErr) && respErr.HTTPStatusCode() == 404
}
