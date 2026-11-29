package workspacepolicy

import "testing"

func TestPolicyRefusesLabelsByWithoutLabels(t *testing.T) {
	b := validRecord()
	b.Workspace.LabelsBy = 997
	if Validate(b) == nil {
		t.Fatal("LabelsBy without labels accepted")
	}
	b = validRecord()
	b.Workspace.Labels, b.Workspace.LabelsBy = map[string]string{"Board": "x"}, 997
	if Validate(b) == nil {
		t.Fatal("invalid label accepted")
	}
	b.Workspace.Labels = map[string]string{}
	if Validate(b) == nil {
		t.Fatal("empty labels accepted")
	}
	b.Workspace.Labels = map[string]string{"board": "brd_x1"}
	if err := Validate(b); err != nil {
		t.Fatal(err)
	}
}
