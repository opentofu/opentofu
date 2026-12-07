// Copyright (c) The OpenTofu Authors
// SPDX-License-Identifier: MPL-2.0
// Copyright (c) 2023 HashiCorp, Inc.
// SPDX-License-Identifier: MPL-2.0

package tofu

import (
	"github.com/opentofu/opentofu/internal/lang/marks"
	"github.com/zclconf/go-cty/cty"
)

// sensitiveMarksEqual filters out any non-sensitive marks and then uses
// marksEqual to compare the resulting lists.
func sensitiveMarksEqual(a, b []cty.PathValueMarks) bool {
	a = filterNonTargetMarks(a, marks.Sensitive)
	b = filterNonTargetMarks(b, marks.Sensitive)
	return marksEqual(a, b)
}

// filterNonTargetMarks makes a copy of PathValueMarks and filters out every
// non-target mark.
func filterNonTargetMarks(pvms []cty.PathValueMarks, target interface{}) []cty.PathValueMarks {
	pvmsCopy := make([]cty.PathValueMarks, 0, len(pvms))

	for _, pvm := range pvms {
		pvmCopy := copyPathValueMarks(pvm)

		// Remove non-target marks
		for k := range pvm.Marks {
			if k != target {
				delete(pvmCopy.Marks, k)
			}
		}

		// Add path if it still has marks
		if len(pvmCopy.Marks) != 0 {
			pvmsCopy = append(pvmsCopy, pvmCopy)
		}
	}

	return pvmsCopy
}

// marksEqual compares 2 unordered sets of PathValue marks for equality, with
// the comparison using the cty.PathValueMarks.Equal method.
func marksEqual(a, b []cty.PathValueMarks) bool {
	return marks.MarksEqual(a, b)
}

func copyPathValueMarks(marks cty.PathValueMarks) cty.PathValueMarks {
	newMarks := make(cty.ValueMarks, len(marks.Marks))
	result := cty.PathValueMarks{Path: marks.Path}
	for k, v := range marks.Marks {
		newMarks[k] = v
	}
	result.Marks = newMarks
	return result
}

// combinePathValueMarks will combine the marks from two sets of marks with paths, ensuring that we don't duplicate marks
// for the same path, but instead combine the marks for the same path
// This ensures that we don't lose user marks when combining 2 different sets of marks for the same path
func combinePathValueMarks(a, b []cty.PathValueMarks) []cty.PathValueMarks {
	return marks.CombinePathValueMarks(a, b)
}

// removeEphemeralMarks is meant to remove the marks.Ephemeral from any cty.PathValueMarks.
// This is needed to remove the aforementioned mark from the attributes of a value
// before marking the whole value with marks.Ephemeral.
func removeEphemeralMarks(ms []cty.PathValueMarks) []cty.PathValueMarks {
	res := make([]cty.PathValueMarks, len(ms))
	for i, mark := range ms {
		// Since we are preparing to mark the whole value as ephemeral, we want to remove any other
		// possible downstream ephemeral marks to avoid having the same mark on multiple layers.
		delete(mark.Marks, marks.Ephemeral)
		res[i] = mark
	}
	return res
}
