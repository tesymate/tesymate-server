package httpapi

import (
	"errors"
	"net/http"
	"testing"

	"github.com/tesymate/tesymate-server/internal/api"
)

func TestHealth(t *testing.T) {
	for _, tc := range []struct {
		name           string
		dbErr          error
		mqttOn, mqttUp bool
		status         api.HealthStatus
		database       api.HealthDatabase
		mqtt           api.HealthMqtt
		code           int
	}{
		{"all ok", nil, true, true, api.HealthStatusOk, api.HealthDatabaseOk, api.HealthMqttOk, http.StatusOK},
		{"mqtt off", nil, false, false, api.HealthStatusOk, api.HealthDatabaseOk, api.HealthMqttDisabled, http.StatusOK},
		{"mqtt down", nil, true, false, api.HealthStatusDegraded, api.HealthDatabaseOk, api.HealthMqttDown, http.StatusOK},
		{"database down", errors.New("down"), true, true, api.HealthStatusDegraded, api.HealthDatabaseDown, api.HealthMqttOk, http.StatusServiceUnavailable},
	} {
		h, code := health(tc.dbErr, tc.mqttOn, tc.mqttUp)
		if h.Status != tc.status || h.Database != tc.database || h.Mqtt != tc.mqtt || code != tc.code {
			t.Errorf("%s: got %s/%s/%s %d", tc.name, h.Status, h.Database, h.Mqtt, code)
		}
		// Clients without a key recognise the server by this name (the app's connect screen).
		if h.Service == nil || *h.Service != "tesymate" {
			t.Errorf("%s: service = %v, want tesymate", tc.name, h.Service)
		}
	}
}
