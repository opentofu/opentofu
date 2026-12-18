// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package configschema

import (
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/opentofu/opentofu/internal/addrs"
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/opentofu/opentofu/internal/tfdiags"
	"github.com/zclconf/go-cty/cty"
)

func TestBlockValueMarks(t *testing.T) {
	schema := &Block{
		Attributes: map[string]*Attribute{
			"unsensitive": {
				Type:     cty.String,
				Optional: true,
			},
			"sensitive": {
				Type:      cty.String,
				Sensitive: true,
			},
			"nested": {
				NestedType: &Object{
					Attributes: map[string]*Attribute{
						"boop": {
							Type: cty.String,
						},
						"honk": {
							Type:      cty.String,
							Sensitive: true,
						},
					},
					Nesting: NestingList,
				},
			},
			"deprecated": {
				Type:               cty.String,
				Deprecated:         true,
				DeprecationMessage: "I'm deprecated",
			},
		},

		BlockTypes: map[string]*NestedBlock{
			"list": {
				Nesting: NestingList,
				Block: Block{
					Attributes: map[string]*Attribute{
						"unsensitive": {
							Type:     cty.String,
							Optional: true,
						},
						"sensitive": {
							Type:      cty.String,
							Sensitive: true,
						},
						"deprecated": {
							Type:               cty.String,
							Deprecated:         true,
							DeprecationMessage: "I'm deprecated",
						},
					},
				},
			},
		},
	}
	ephemeralSchema := func(s *Block) *Block {
		cp := *s
		cp.Ephemeral = true
		return &cp
	}(schema)

	addr := &addrs.AbsResourceInstance{Module: addrs.ModuleInstance{{Name: "name"}}}
	depMark := deprecationMark(addr, cty.Path{}.GetAttr("deprecated"), "I'm deprecated")
	depMark0 := deprecationMark(addr, cty.Path{}.GetAttr("list").IndexInt(0).GetAttr("deprecated"), "I'm deprecated")
	depMark1 := deprecationMark(addr, cty.Path{}.GetAttr("list").IndexInt(1).GetAttr("deprecated"), "I'm deprecated")

	testCases := []struct {
		name   string
		schema *Block
		given  cty.Value
		expect cty.Value
	}{
		{"unknown object",
			schema,
			cty.UnknownVal(schema.ImpliedType()),
			cty.UnknownVal(schema.ImpliedType()),
		},
		{"null object",
			schema,
			cty.NullVal(schema.ImpliedType()),
			cty.NullVal(schema.ImpliedType()),
		},
		{"object with unknown attributes and blocks",
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.UnknownVal(cty.String),
				"unsensitive": cty.UnknownVal(cty.String),
				"deprecated":  cty.UnknownVal(cty.String),
				"nested": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"boop": cty.String,
					"honk": cty.String,
				}))),
				"list": cty.UnknownVal(schema.BlockTypes["list"].ImpliedType()),
			}),
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.UnknownVal(cty.String).Mark(marks.Sensitive),
				"unsensitive": cty.UnknownVal(cty.String),
				"deprecated":  cty.UnknownVal(cty.String).Mark(depMark),
				"nested": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"boop": cty.String,
					"honk": cty.String,
				}))),
				"list": cty.UnknownVal(schema.BlockTypes["list"].ImpliedType()),
			}),
		},
		{"object with block value",
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.NullVal(cty.String),
				"unsensitive": cty.UnknownVal(cty.String),
				"deprecated":  cty.UnknownVal(cty.String),
				"nested": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"boop": cty.String,
					"honk": cty.String,
				}))),
				"list": cty.ListVal([]cty.Value{
					cty.ObjectVal(map[string]cty.Value{
						"sensitive":   cty.UnknownVal(cty.String),
						"unsensitive": cty.UnknownVal(cty.String),
						"deprecated":  cty.UnknownVal(cty.String),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"sensitive":   cty.NullVal(cty.String),
						"unsensitive": cty.NullVal(cty.String),
						"deprecated":  cty.NullVal(cty.String),
					}),
				}),
			}),
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.NullVal(cty.String).Mark(marks.Sensitive),
				"unsensitive": cty.UnknownVal(cty.String),
				"deprecated":  cty.UnknownVal(cty.String).Mark(depMark),
				"nested": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"boop": cty.String,
					"honk": cty.String,
				}))),
				"list": cty.ListVal([]cty.Value{
					cty.ObjectVal(map[string]cty.Value{
						"sensitive":   cty.UnknownVal(cty.String).Mark(marks.Sensitive),
						"unsensitive": cty.UnknownVal(cty.String),
						"deprecated":  cty.UnknownVal(cty.String).Mark(depMark0),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"sensitive":   cty.NullVal(cty.String).Mark(marks.Sensitive),
						"unsensitive": cty.NullVal(cty.String),
						"deprecated":  cty.NullVal(cty.String).Mark(depMark1),
					}),
				}),
			}),
		},
		{"object with known values and nested attribute",
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.StringVal("foo"),
				"unsensitive": cty.StringVal("bar"),
				"deprecated":  cty.StringVal("baz"),
				"nested": cty.ListVal([]cty.Value{
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.StringVal("foo"),
						"honk": cty.StringVal("bar"),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.NullVal(cty.String),
						"honk": cty.NullVal(cty.String),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.UnknownVal(cty.String),
						"honk": cty.UnknownVal(cty.String),
					}),
				}),
				"list": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"sensitive":   cty.String,
					"unsensitive": cty.String,
					"deprecated":  cty.String,
				}))),
			}),
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.StringVal("foo").Mark(marks.Sensitive),
				"unsensitive": cty.StringVal("bar"),
				"deprecated":  cty.StringVal("baz").Mark(depMark),
				"nested": cty.ListVal([]cty.Value{
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.StringVal("foo"),
						"honk": cty.StringVal("bar").Mark(marks.Sensitive),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.NullVal(cty.String),
						"honk": cty.NullVal(cty.String).Mark(marks.Sensitive),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.UnknownVal(cty.String),
						"honk": cty.UnknownVal(cty.String).Mark(marks.Sensitive),
					}),
				}),
				"list": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"sensitive":   cty.String,
					"unsensitive": cty.String,
					"deprecated":  cty.String,
				}))),
			}),
		},
		{"object with known values and nested attribute for an ephemeral schema",
			ephemeralSchema,
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.StringVal("foo"),
				"unsensitive": cty.StringVal("bar"),
				"deprecated":  cty.StringVal("baz"),
				"nested": cty.ListVal([]cty.Value{
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.StringVal("foo"),
						"honk": cty.StringVal("bar"),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.NullVal(cty.String),
						"honk": cty.NullVal(cty.String),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.UnknownVal(cty.String),
						"honk": cty.UnknownVal(cty.String),
					}),
				}),
				"list": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"sensitive":   cty.String,
					"unsensitive": cty.String,
					"deprecated":  cty.String,
				}))),
			}),
			cty.ObjectVal(map[string]cty.Value{
				"sensitive":   cty.StringVal("foo").Mark(marks.Sensitive),
				"unsensitive": cty.StringVal("bar"),
				"deprecated":  cty.StringVal("baz").Mark(depMark),
				"nested": cty.ListVal([]cty.Value{
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.StringVal("foo"),
						"honk": cty.StringVal("bar").Mark(marks.Sensitive),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.NullVal(cty.String),
						"honk": cty.NullVal(cty.String).Mark(marks.Sensitive),
					}),
					cty.ObjectVal(map[string]cty.Value{
						"boop": cty.UnknownVal(cty.String),
						"honk": cty.UnknownVal(cty.String).Mark(marks.Sensitive),
					}),
				}),
				"list": cty.NullVal(cty.List(cty.Object(map[string]cty.Type{
					"sensitive":   cty.String,
					"unsensitive": cty.String,
					"deprecated":  cty.String,
				}))),
			}).Mark(marks.Ephemeral),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.given.MarkWithPaths(tc.schema.ValueMarks(tc.given, nil, addr))
			if !got.RawEquals(tc.expect) {
				t.Fatalf("\nexpected: %#v\ngot:      %#v\n", tc.expect, got)
			}
		})
	}
}

func TestValidEphemeralReference(t *testing.T) {
	schema := &Block{
		Attributes: map[string]*Attribute{
			"id": {
				Type: cty.String,
			},
			"secret": {
				Type: cty.String,
			},
			"secret_wo": {
				Type:      cty.String,
				WriteOnly: true,
			},
		},
		BlockTypes: map[string]*NestedBlock{
			"nested_simple": {
				Block: Block{
					Attributes: map[string]*Attribute{},
					BlockTypes: map[string]*NestedBlock{
						"inner_nested_simple": {
							Nesting: NestingSingle,
							Block: Block{
								Attributes: map[string]*Attribute{
									"inner_nested_simple_attr": {
										Type:      cty.DynamicPseudoType,
										WriteOnly: true,
									},
								},
							},
						},
					},
				},
				Nesting: NestingSingle,
			},
			"nested_set": {
				Block: Block{
					Attributes: map[string]*Attribute{},
					BlockTypes: map[string]*NestedBlock{
						"inner_nested_set": {
							Nesting: NestingSingle,
							Block: Block{
								Attributes: map[string]*Attribute{
									"inner_nested_set_attr": {
										Type:      cty.DynamicPseudoType,
										WriteOnly: true,
									},
								},
							},
						},
					},
				},
				Nesting: NestingSet,
			},
		},
	}
	tests := map[string]struct {
		schema *Block
		val    cty.Value

		want tfdiags.Diagnostics
	}{
		"nil schema with no ephemeral mark": {
			nil,
			cty.UnknownVal(cty.String),
			nil,
		},
		"nil schema with ephemeral mark": {
			nil,
			cty.ObjectVal(map[string]cty.Value{
				"id":        cty.StringVal("id value"),
				"secret":    cty.StringVal("secret value"),
				"secret_wo": cty.StringVal("secret value").Mark(marks.Ephemeral),
			}),
			tfdiags.Diagnostics{}.Append(
				tfdiags.AttributeValue(
					tfdiags.Error,
					"Ephemeral value used in non-ephemeral context",
					fmt.Sprintf("Attribute %q is referencing an ephemeral value but ephemeral values can be referenced only by other ephemeral attributes or by write-only ones.", ".secret_wo"),
					cty.Path{cty.GetAttrStep{Name: "secret_wo"}},
				),
			),
		},
		"schema is ephemeral": {
			&Block{
				Ephemeral: true,
			},
			cty.UnknownVal(cty.String),
			nil,
		},
		"no checks if the value contains no ephemeral": {
			schema,
			cty.StringVal("test"),
			nil,
		},
		"write only argument is referencing ephemeral value": {
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"id":        cty.StringVal("id value"),
				"secret":    cty.StringVal("secret value"),
				"secret_wo": cty.StringVal("secret value").Mark(marks.Ephemeral),
			}),
			nil,
		},
		"error when an write-only and a non-write-only contain ephemeral": {
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"id":        cty.StringVal("id value"),
				"secret":    cty.StringVal("secret value").Mark(marks.Ephemeral),
				"secret_wo": cty.StringVal("secret value").Mark(marks.Ephemeral),
			}),
			tfdiags.Diagnostics{}.Append(
				tfdiags.AttributeValue(
					tfdiags.Error,
					"Ephemeral value used in non-ephemeral context",
					fmt.Sprintf("Attribute %q is referencing an ephemeral value but ephemeral values can be referenced only by other ephemeral attributes or by write-only ones.", ".secret"),
					cty.Path{cty.GetAttrStep{Name: "secret"}},
				),
			),
		},
		"find the right DynamicPseudoType attribute": {
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"id":        cty.StringVal("id value"),
				"secret_wo": cty.StringVal("secret value").Mark(marks.Ephemeral),
				"nested_simple": cty.ObjectVal(map[string]cty.Value{
					"inner_nested_simple": cty.ObjectVal(map[string]cty.Value{
						"inner_nested_simple_attr": cty.ObjectVal(map[string]cty.Value{
							"attribute_not_in_schema": cty.StringVal("test val").Mark(marks.Ephemeral),
						}),
					}),
				}),
			}),
			nil,
		},
		"error when attribute is not in the schema": {
			schema,
			cty.ObjectVal(map[string]cty.Value{
				"id":        cty.StringVal("id value"),
				"secret_wo": cty.StringVal("secret value").Mark(marks.Ephemeral),
				"nested_simple": cty.ObjectVal(map[string]cty.Value{
					"inner_nested_simple": cty.ObjectVal(map[string]cty.Value{
						"block_not_in_schema": cty.ObjectVal(map[string]cty.Value{
							"attribute_not_in_schema": cty.StringVal("test val").Mark(marks.Ephemeral),
						}),
					}),
				}),
			}),
			tfdiags.Diagnostics{}.Append(
				tfdiags.AttributeValue(
					tfdiags.Error,
					"Ephemeral value used in non-ephemeral context",
					fmt.Sprintf(
						`Attribute %q is referencing an ephemeral value but ephemeral values can be referenced only by other ephemeral attributes or by write-only ones.`,
						".nested_simple.inner_nested_simple.block_not_in_schema.attribute_not_in_schema",
					),
					cty.GetAttrPath("nested_simple").GetAttr("inner_nested_simple").GetAttr("block_not_in_schema").GetAttr("attribute_not_in_schema"),
				),
			),
		},
	}

	lookupAttributeDiag := func(forPath cty.Path, in tfdiags.Diagnostics) tfdiags.Diagnostic {
		for _, i := range in {
			p := tfdiags.GetAttribute(i)
			if p.Equals(forPath) {
				return i
			}
		}
		return nil
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			diags := tt.schema.ValidateEphemeralReferences(tt.val)
			if want, got := len(tt.want), len(diags); want != got {
				t.Errorf("wrong number of diags. want: %d; got: %d", want, got)
			}
			for _, d := range diags {
				attributePath := tfdiags.GetAttribute(d)
				wantDiag := lookupAttributeDiag(attributePath, tt.want)
				if wantDiag == nil {
					t.Errorf("got a diagnostic with a path (%s) that is not expected: %s", attributePath, d)
					continue
				}
				gotDesc := d.Description()
				wantDesc := wantDiag.Description()
				if diff := cmp.Diff(wantDesc, gotDesc); diff != "" {
					t.Errorf("%s: unexpected diff in diagnostic description:\n%s", attributePath, diff)
				}
				if want, got := d.Severity(), wantDiag.Severity(); want != got {
					t.Errorf("%s: wrong severity. want %q; got %q", attributePath, want, got)
				}
			}
		})
	}
}
