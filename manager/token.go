package manager

import (
	"errors"
	"strings"
	"unicode"

	"github.com/OpenIoTHub/server-go/config"
	"github.com/OpenIoTHub/utils/models"
	"github.com/golang-jwt/jwt/v5"
)

func decodeSignedToken(key, tokenStr string) (*models.TokenClaims, error) {
	if err := checkTokenLen(tokenStr); err != nil {
		return nil, err
	}
	if key == "" {
		return nil, errors.New("login key is empty")
	}
	parser := jwt.NewParser(jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	claims := &models.TokenClaims{}
	token, err := parser.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (interface{}, error) {
		return []byte(key), nil
	})
	if err != nil {
		return nil, err
	}
	if token == nil || !token.Valid {
		return nil, errors.New("token invalid")
	}
	return claims, nil
}

// decodeUnverifiedToken 只解析网关登录 token，不验签。
// 这是现网协议行为：GatewayLogin 默认不验签，避免已部署的网关无法登录。
func decodeUnverifiedToken(tokenStr string) (*models.TokenClaims, error) {
	if err := checkTokenLen(tokenStr); err != nil {
		return nil, err
	}
	parser := jwt.NewParser(jwt.WithoutClaimsValidation())
	claims := &models.TokenClaims{}
	token, _, err := parser.ParseUnverified(tokenStr, claims)
	if err != nil {
		return nil, err
	}
	if token == nil {
		return nil, errors.New("token is nil")
	}
	return claims, nil
}

func decodeGatewayToken(tokenStr string) (*models.TokenClaims, error) {
	if config.VerifyGatewayToken {
		claims, err := decodeSignedToken(config.ConfigMode.Security.LoginKey, tokenStr)
		if err != nil {
			return nil, err
		}
		if !claims.IfContainPermission(models.PermissionGatewayLogin) {
			return nil, errors.New("token type err ,not gateway")
		}
		return claims, nil
	}
	return decodeUnverifiedToken(tokenStr)
}

func checkTokenLen(tokenStr string) error {
	if tokenStr == "" || len(tokenStr) > maxTokenLen {
		return errors.New("token length invalid")
	}
	return nil
}

func validRunID(id string) bool {
	if id == "" || len(id) > maxRunIDLen {
		return false
	}
	if strings.ContainsAny(id, "\r\n") {
		return false
	}
	return true
}

func clipMeta(s string) string {
	if len(s) <= maxMetaLen {
		return s
	}
	return s[:maxMetaLen]
}

func validDomain(domain string) bool {
	if domain == "" || len(domain) > maxDomainLen {
		return false
	}
	if strings.ContainsAny(domain, " \t\r\n/\\") {
		return false
	}
	for _, r := range domain {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validRemoteIP(ip string) bool {
	if ip == "" || len(ip) > maxRemoteIPLen {
		return false
	}
	return !strings.ContainsAny(ip, " \t\r\n")
}

func validCredential(s string) bool {
	return len(s) <= maxCredentialLen
}
