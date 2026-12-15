//go:build unit

package admin

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelExcludedDatesRequestResponse(t *testing.T) {
	var request channelTimePricingRequest
	require.NoError(t, json.Unmarshal([]byte("{\"timezone\":\"Asia/Shanghai\",\"weekdays_only\":true,\"excluded_dates\":[\"10-01\",\"2027-01-01\"],\"periods\":[{\"start_time\":\"09:00\",\"end_time\":\"12:00\",\"multiplier\":2}]}"), &request))
	config := timePricingRequestToService(&request)
	response := timePricingToResponse(config)
	require.Equal(t, request.ExcludedDates, response.ExcludedDates)
	response.ExcludedDates[0] = "09-30"
	require.Equal(t, "10-01", config.ExcludedDates[0])
	config.ExcludedDates[0] = "10-02"
	require.Equal(t, "10-01", request.ExcludedDates[0])
}
