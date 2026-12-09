package completenesshttp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/completenesshttp"
)

func TestWriteAlreadySet_Answers422KeyedByTheWireMember(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	err := fmt.Errorf("fill batch: %w", &completeness.AlreadySetError{Kind: completeness.KindBatch, Fields: []string{"expiry_date", "manufacturer_name"}})
	require.True(t, completenesshttp.WriteAlreadySet(rec, err, map[string]string{"expiry_date": "expiry"}))
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	var body struct {
		Error  string              `json:"error"`
		Errors map[string][]string `json:"errors"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, completenesshttp.ErrCodeFieldAlreadySet, body.Error)
	require.Equal(t, map[string][]string{"expiry": {"field_already_set"}, "manufacturer_name": {"field_already_set"}}, body.Errors)
}

func TestWriteAlreadySet_LeavesAnyOtherErrorAlone(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	require.False(t, completenesshttp.WriteAlreadySet(rec, errors.New("boom"), nil))
	require.False(t, completenesshttp.WriteAlreadySet(rec, nil, nil))
	require.Equal(t, 0, rec.Body.Len())
}
