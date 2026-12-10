package types

import (
	"encoding/json"
	"testing"
	"time"

	agglayertypes "github.com/agglayer/aggkit/aggkit/agglayer/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

// testRawURLError and testRedactedURLError are shared across the MarshalJSON redaction tests
// below: a raw error message embedding a backend URL/host, and the string it must redact to
// (see common.RedactSensitive, vector V1)
const (
	testRawURLError      = `Post "http://1.2.3.4:8545": dial tcp 1.2.3.4:8545: connect: no route to host`
	testRedactedURLError = `Post <redacted-url>: dial tcp <redacted-host>: connect: no route to host`
)

func TestBridgeTypeString(t *testing.T) {
	require.Equal(t, "L1->L2", BridgeTypeL1ToL2.String())
	require.Equal(t, "L2->L1", BridgeTypeL2ToL1.String())
	require.Equal(t, "L2->L2", BridgeTypeL2ToL2.String())
	require.Equal(t, "Unknown(99)", BridgeType(99).String())
}

func TestBridgeStepString(t *testing.T) {
	require.Equal(t, "WaitingGERUpdate", StepWaitingGERUpdate.String())
	require.Equal(t, "WaitingLERUpdate", StepWaitingLERUpdate.String())
	require.Equal(t, "PendingInclusion", StepPendingInclusion.String())
	require.Equal(t, "CertificatePending", StepCertificatePending.String())
	require.Equal(t, "WaitL1SettledGER", StepWaitL1SettledGER.String())
	require.Equal(t, "WaitingL1InfoLeafAvailable", StepWaitingL1InfoLeafAvailable.String())
	require.Equal(t, "WaitingGERInjection", StepWaitingGERInjection.String())
	require.Equal(t, "WaitingClaim", StepWaitingClaim.String())
	require.Equal(t, "Claimed", StepClaimed.String())
	require.Equal(t, "Unknown(99)", BridgeStep(99).String())
}

func TestStepStatusString(t *testing.T) {
	require.Equal(t, "pending", StepStatusPending.String())
	require.Equal(t, "inProgress", StepStatusInProgress.String())
	require.Equal(t, "done", StepStatusDone.String())
	require.Equal(t, "error", StepStatusError.String())
	require.Equal(t, "Unknown(99)", StepStatus(99).String())
}

func TestStepErrorTypeString(t *testing.T) {
	require.Equal(t, "transient", StepErrorTransient.String())
	require.Equal(t, "permanent", StepErrorPermanent.String())
	require.Equal(t, "exhausted", StepErrorExhausted.String())
	require.Equal(t, "Unknown(99)", StepErrorType(99).String())
}

func TestErrorStepMarshalJSON(t *testing.T) {
	errStep := ErrorStep{
		ErrorType:   StepErrorTransient,
		RetryCount:  2,
		Description: []string{"timeout waiting for GER update", "timeout waiting for GER update"},
	}
	data, err := json.Marshal(errStep)
	require.NoError(t, err)

	require.JSONEq(t, `{
		"error_type": 0,
		"error_type_string": "transient",
		"retry_count": 2,
		"description": ["timeout waiting for GER update", "timeout waiting for GER update"]
	}`, string(data))

	var decoded ErrorStep
	require.NoError(t, json.Unmarshal(data, &decoded))
	expected := errStep
	expected.ErrorTypeString = errStep.ErrorType.String()
	require.Equal(t, expected, decoded)
}

// TestErrorStepMarshalJSONRedactsDescription is the defensive MarshalJSON layer (see
// common.RedactSensitiveSlice): a raw backend URL in Description must never reach the wire,
// even if some future caller builds an ErrorStep without going through an already-redacted
// construction site
func TestErrorStepMarshalJSONRedactsDescription(t *testing.T) {
	errStep := ErrorStep{
		ErrorType:   StepErrorTransient,
		RetryCount:  1,
		Description: []string{testRawURLError},
	}

	data, err := json.Marshal(errStep)
	require.NoError(t, err)

	require.NotContains(t, string(data), "://")
	require.NotContains(t, string(data), "1.2.3.4")
	require.JSONEq(t, `{
		"error_type": 0,
		"error_type_string": "transient",
		"retry_count": 1,
		"description": ["`+testRedactedURLError+`"]
	}`, string(data))

	// the input slice element must not be mutated by marshaling
	require.Equal(t, testRawURLError, errStep.Description[0])
}

// TestErrorDataMarshalJSON pins ErrorData's defensive MarshalJSON: Message is redacted the same
// way ErrorStep.Description is
func TestErrorDataMarshalJSON(t *testing.T) {
	errData := ErrorData{Code: 502, Message: testRawURLError}

	data, err := json.Marshal(errData)
	require.NoError(t, err)

	require.NotContains(t, string(data), "://")
	require.NotContains(t, string(data), "1.2.3.4")
	require.JSONEq(t, `{
		"code": 502,
		"message": "`+testRedactedURLError+`"
	}`, string(data))

	// the input struct must not be mutated by marshaling (value receiver)
	require.Equal(t, testRawURLError, errData.Message)
}

func TestLERTypeString(t *testing.T) {
	require.Equal(t, "NA", LERTypeNA.String())
	require.Equal(t, "Mainnet", LERTypeMainnet.String())
	require.Equal(t, "Local", LERTypeLocal.String())
	require.Equal(t, "Unknown(99)", LERType(99).String())
}

func TestDurationJSONRoundTrip(t *testing.T) {
	d := NewDuration(5 * time.Minute)
	data, err := json.Marshal(d)
	require.NoError(t, err)
	require.JSONEq(t, `"5m0s"`, string(data))

	var decoded Duration
	require.NoError(t, json.Unmarshal(data, &decoded))
	require.Equal(t, d.Duration, decoded.Duration)

	require.Error(t, json.Unmarshal([]byte(`"not-a-duration"`), &decoded))
	require.Error(t, json.Unmarshal([]byte(`123`), &decoded))
}

func TestGERDataMarshalJSON(t *testing.T) {
	ger := common.HexToHash("0x0a")
	gerData := GERData{
		NetworkID: 1,
		GER:       &ger,
		LERType:   LERTypeLocal,
	}
	data, err := json.Marshal(gerData)
	require.NoError(t, err)

	require.JSONEq(t, `{
		"network_id": 1,
		"ger": "0x000000000000000000000000000000000000000000000000000000000000000a",
		"ler_type": 2,
		"ler_type_string": "Local"
	}`, string(data))

	var decoded GERData
	require.NoError(t, json.Unmarshal(data, &decoded))
	expected := gerData
	expected.LERTypeString = gerData.LERType.String()
	require.Equal(t, expected, decoded)
}

func TestCertificateDataMarshalJSON(t *testing.T) {
	settlementTxHash := common.HexToHash("0x02")
	cert := CertificateData{
		CertificateID:    common.HexToHash("0x01"),
		Status:           agglayertypes.Settled,
		SettlementTxHash: &settlementTxHash,
	}
	data, err := json.Marshal(cert)
	require.NoError(t, err)

	require.JSONEq(t, `{
		"certificate_id": "0x0000000000000000000000000000000000000000000000000000000000000001",
		"status": 4,
		"status_string": "Settled",
		"settlement_tx_hash": "0x0000000000000000000000000000000000000000000000000000000000000002"
	}`, string(data))

	var decoded CertificateData
	require.NoError(t, json.Unmarshal(data, &decoded))
	expected := cert
	expected.StatusString = cert.Status.String()
	require.Equal(t, expected, decoded)
}

// TestCertificateDataMarshalJSONRedactsError pins the defensive redaction of CertificateData's
// Error field (agglayer's own business-error text, which could still embed a URL)
func TestCertificateDataMarshalJSONRedactsError(t *testing.T) {
	cert := CertificateData{
		CertificateID: common.HexToHash("0x01"),
		Status:        agglayertypes.InError,
		Error:         testRawURLError,
	}

	data, err := json.Marshal(cert)
	require.NoError(t, err)

	require.NotContains(t, string(data), "://")
	require.NotContains(t, string(data), "1.2.3.4")

	// the input struct must not be mutated by marshaling (value receiver)
	require.Equal(t, testRawURLError, cert.Error)
}
