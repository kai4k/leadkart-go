package companylicence

import (
	"time"

	"github.com/leadkart/leadkart-go/internal/common/expiry"
)

// Licences are issued in India, so their days are Indian Standard Time (UTC+05:30).
const istOffsetMinutes = 330

// BusinessDay is the date at now's moment by which a licence is judged in force.
func BusinessDay(now time.Time) time.Time { return expiry.BusinessDay(now, istOffsetMinutes) }
