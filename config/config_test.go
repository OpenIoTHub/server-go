package config

import "testing"

func TestVerifyGatewayTokenDefaultsOff(t *testing.T) {
	loadVerifyGatewayToken([]byte("security:\n  login_key: abc\n"))
	if VerifyGatewayToken {
		t.Fatal("未配置时不应开启网关验签")
	}
	loadVerifyGatewayToken([]byte("security:\n  verify_gateway_token: true\n"))
	if !VerifyGatewayToken {
		t.Fatal("配置打开后应校验网关 token")
	}
	VerifyGatewayToken = false
}
