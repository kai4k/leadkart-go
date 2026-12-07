package bulkimport_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/bulkimport"
)

func TestVerdicts_FailCollectsCodesPerField(t *testing.T) {
	t.Parallel()
	v := bulkimport.NewVerdicts(3)
	v.Fail(2, "email", "invalid")
	v.Fail(2, "email", "already_member")
	v.Fail(2, "email", "invalid") // the same code once
	v.Fail(2, "name", "required")

	got := v.Results()
	require.Len(t, got, 3)
	require.Equal(t, []string{"invalid", "already_member"}, got[2].Errors["email"])
	require.Equal(t, []string{"required"}, got[2].Errors["name"])
	require.False(t, got[2].OK)
	require.Equal(t, 2, got[2].Index)
	require.True(t, v.Failed(2))
	require.False(t, v.Failed(0))
	require.False(t, v.OK())
	require.Equal(t, 1, v.FailedCount())
	require.Equal(t, bulkimport.RowResult{Index: 0, OK: true}, got[0])
	require.Equal(t, bulkimport.RowResult{Index: 1, OK: true}, got[1])
}

func TestVerdicts_CreatedAndWarn(t *testing.T) {
	t.Parallel()
	v := bulkimport.NewVerdicts(1)
	v.Created(0, "m-1")
	v.Warn(0, "person_existed")
	v.Warn(0, "person_existed") // the same code once

	require.True(t, v.OK())
	require.Equal(t, 0, v.FailedCount())
	got := v.Results()
	require.Equal(t, []bulkimport.RowResult{{Index: 0, OK: true, ID: "m-1", Warnings: []string{"person_existed"}}}, got)
	b, err := json.Marshal(got[0])
	require.NoError(t, err)
	require.JSONEq(t, `{"index":0,"ok":true,"id":"m-1","warnings":["person_existed"]}`, string(b))
}

func TestVerdicts_WireShapeLeavesEmptyMembersOut(t *testing.T) {
	t.Parallel()
	v := bulkimport.NewVerdicts(2)
	v.Fail(1, "email", "duplicate_in_import")
	b, err := json.Marshal(v.Results())
	require.NoError(t, err)
	require.JSONEq(t, `[{"index":0,"ok":true},{"index":1,"ok":false,"errors":{"email":["duplicate_in_import"]}}]`, string(b))
}

func TestVerdicts_EmptyChunkIsOK(t *testing.T) {
	t.Parallel()
	v := bulkimport.NewVerdicts(0)
	require.True(t, v.OK())
	require.Empty(t, v.Results())
}
