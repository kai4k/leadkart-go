package completeness_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/completeness"
	"github.com/leadkart/leadkart-go/internal/common/errs"
)

func TestAlreadySetError_MatchesTheSentinelAndNamesTheFields(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("fill: %w", &completeness.AlreadySetError{Kind: completeness.KindBatch, Fields: []string{"expiry_date", "mrp"}})
	require.ErrorIs(t, err, completeness.ErrAlreadySet)
	set, ok := errors.AsType[*completeness.AlreadySetError](err)
	require.True(t, ok)
	require.Equal(t, []string{"expiry_date", "mrp"}, set.Fields)
	require.Equal(t, errs.KindConflict, errs.KindOf(err))
	require.Contains(t, err.Error(), "batch")
	require.Contains(t, err.Error(), "expiry_date, mrp")
}

func TestCheckAuthor_ExactlyOneOfMemberAndOperator(t *testing.T) {
	t.Parallel()
	member, operator := uuid.NewString(), uuid.New()
	for name, tc := range map[string]struct {
		member   string
		operator uuid.UUID
		ok       bool
	}{
		"a member":            {member: member, ok: true},
		"an operator":         {operator: operator, ok: true},
		"neither":             {},
		"both":                {member: member, operator: operator},
		"a member not a uuid": {member: "m-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := completeness.CheckAuthor(tc.member, tc.operator)
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, completeness.ErrAuthor)
		})
	}
}

func TestNoteCodes_AreTheWireCodes(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"invalid", "too_long", "invalid_characters"},
		[]string{completeness.NoteInvalid, completeness.NoteTooLong, completeness.NoteInvalidCharacters})
}
