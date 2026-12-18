package authorship_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/leadkart/leadkart-go/internal/common/authorship"
)

type memberID string

func TestMember_TheSessionMembershipIsNeverTheAuthorOfAnOperatorsWork(t *testing.T) {
	t.Parallel()
	require.Equal(t, memberID("m-1"), authorship.Member(memberID("m-1"), ""), "a member's own work")
	require.Equal(t, memberID(""), authorship.Member(memberID("m-1"), "person-1"), "an operator's: no membership")
}
