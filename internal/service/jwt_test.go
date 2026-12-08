package service

import (
	"errors"
	"testing"
	"time"

	"helpdesk/internal/model"

	"github.com/golang-jwt/jwt/v5"
)

func TestJWTManagerAccessAndRefreshSeparation(t *testing.T) {
	mgr := NewJWTManager("access-secret-key", "refresh-secret-key", 15*time.Minute, time.Hour)
	user := &model.User{
		ID:   42,
		Role: model.RoleStaff,
	}

	pair, err := mgr.GenerateTokenPair(user)
	if err != nil {
		t.Fatalf("GenerateTokenPair failed: %v", err)
	}

	accessClaims, err := mgr.VerifyAccessToken(pair.AccessToken)
	if err != nil {
		t.Fatalf("VerifyAccessToken failed: %v", err)
	}
	if accessClaims.UserID != 42 || accessClaims.Role != model.RoleStaff {
		t.Fatalf("unexpected access claims: %+v", accessClaims)
	}

	if _, err := mgr.VerifyRefreshToken(pair.AccessToken); err == nil {
		t.Fatal("expected access token to be rejected as refresh token")
	}
	if _, err := mgr.VerifyAccessToken(pair.RefreshToken); err == nil {
		t.Fatal("expected refresh token to be rejected as access token")
	}

	refreshClaims, err := mgr.VerifyRefreshToken(pair.RefreshToken)
	if err != nil {
		t.Fatalf("VerifyRefreshToken failed: %v", err)
	}
	if refreshClaims.UserID != 42 {
		t.Fatalf("unexpected refresh user id: %d", refreshClaims.UserID)
	}
}

func TestJWTManagerRejectsExpiredToken(t *testing.T) {
	mgr := NewJWTManager("access-secret-key", "refresh-secret-key", -1*time.Minute, time.Hour)
	pair, err := mgr.GenerateTokenPair(&model.User{ID: 1, Role: model.RoleCustomer})
	if err != nil {
		t.Fatalf("GenerateTokenPair failed: %v", err)
	}

	if _, err := mgr.VerifyAccessToken(pair.AccessToken); err == nil {
		t.Fatal("expected expired access token to be rejected")
	}
}

func TestJWTManagerRejectsForgedTokens(t *testing.T) {
	mgr := NewJWTManager("access-secret", "refresh-secret", time.Minute, time.Hour)
	claims := Claims{
		UserID: 1, Role: model.RoleAdmin, TokenType: "access",
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))},
	}

	// Properly signed with the right secret, but with a different HMAC algorithm than HS256.
	hs512, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims).SignedString([]byte("access-secret"))
	if err != nil {
		t.Fatalf("sign HS512: %v", err)
	}
	// alg=none: no signature at all.
	none, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("sign none: %v", err)
	}
	// Admin claims signed with the wrong secret.
	wrong, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("guess"))
	// Control: the same claims with the right algorithm and secret are accepted.
	good, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("access-secret"))

	for name, tok := range map[string]string{"HS512": hs512, "none": none, "wrong secret": wrong, "garbage": "a.b.c", "empty": ""} {
		if _, err := mgr.VerifyAccessToken(tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s token: expected ErrInvalidToken, got %v", name, err)
		}
	}
	if _, err := mgr.VerifyAccessToken(good); err != nil {
		t.Fatalf("control token should be valid: %v", err)
	}
}
