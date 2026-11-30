package protocolv2

import (
	"errors"
	"reflect"
	"testing"
)

const labelCreate = `{"version":"superbench.v2","operation":"create","key":"task","request_id":"create","initialize":true,"checkpoint_repository":"repo","repositories":[{"name":"repo","repository":"/example/repo.git"}]`

func TestCreateAcceptsLabels(t *testing.T) {
	r, err := Parse([]byte(labelCreate + `,"labels":{"board":"brd_x1","card":"card_ABC123"}}`))
	if err != nil || !reflect.DeepEqual(r.Labels, map[string]string{"board": "brd_x1", "card": "card_ABC123"}) {
		t.Fatal(r.Labels, err)
	}
	if r, err = Parse([]byte(labelCreate + `}`)); err != nil || r.Labels != nil {
		t.Fatal("labels are optional", err)
	}
	for name, body := range map[string]string{
		"status":  `{"version":"superbench.v2","operation":"status","key":"task","labels":{"board":"a"}}`,
		"empty":   labelCreate + `,"labels":{}}`,
		"null":    labelCreate + `,"labels":null}`,
		"bad key": labelCreate + `,"labels":{"Board":"a"}}`,
		"nested":  labelCreate + `,"labels":{"board":{"a":"b"}}}`,
	} {
		if _, err := Parse([]byte(body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCreateLabelsDuplicateKeyRefused(t *testing.T) {
	if _, err := Parse([]byte(labelCreate + `,"labels":{"card":"a","card":"b"}}`)); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}
