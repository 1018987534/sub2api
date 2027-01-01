//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestExplicitRegistrationEmailAlias(t *testing.T) {
	for _, tc := range []struct {
		email string
		alias bool
	}{
		{"user+gift@gmail.com", true},
		{"user+gift@outlook.com", true},
		{"user+gift@icloud.com", true},
		{"user+gift@proton.me", true},
		{"user+gift@custom.example", true},
		{"+gift@gmail.com", true},
		{"User@GMAIL.com.", true},
		{"user@qq.com.", true},
		{"mask@privaterelay.appleid.com", true},
		{"mask@private.icloud.com", true},
		{"mask@mozmail.com", true},
		{" Mask@Custom.MOZMAIL.COM ", true},
		{"mask@relay.firefox.com", true},
		{"mask@duck.com", true},
		{"mask@simplelogin.com", true},
		{"mask@aleeas.com", true},
		{"Example User <mask@mozmail.com>", true},
		{"Example User <user+tag@gmail.com>", true},
		{"user@gmail.com", false},
		{"first.last@gmail.com", false},
		{"first.last@googlemail.com", false},
		{"first.last@company.example", false},
		{"name-tag@yahoo.com", false},
		{"user@icloud.com", false},
		{"user@proton.me", false},
		{"user@firefox.com", false},
		{"user@notmozmail.com", false},
		{"user@mozmail.com.company.example", false},
		{"not-an-email", false},
		{"", false},
	} {
		t.Run(tc.email, func(t *testing.T) {
			require.Equal(t, tc.alias, isExplicitRegistrationEmailAlias(tc.email))
		})
	}
}

func TestAuthService_Register_RejectsFirstUseOfExplicitEmailAlias(t *testing.T) {
	for _, email := range []string{"newuser+gift@gmail.com", "random@mozmail.com", "random@privaterelay.appleid.com"} {
		t.Run(email, func(t *testing.T) {
			repo := &userRepoStub{nextID: 12}
			svc := newAuthService(repo, map[string]string{SettingKeyRegistrationEnabled: "true"}, nil, nil)
			_, _, err := svc.Register(context.Background(), email, "test-password")
			require.Error(t, err)
			require.Equal(t, "EMAIL_ALIAS_NOT_ALLOWED", infraerrors.FromError(err).Reason)
			require.Empty(t, repo.created, "a first-use alias must not create an account or receive signup benefits")
		})
	}
}

func TestAuthService_RegistrationEmailAliasRejectedBeforeVerification(t *testing.T) {
	svc := newAuthService(&userRepoStub{}, map[string]string{
		SettingKeyRegistrationEnabled: "true",
		SettingKeyEmailVerifyEnabled:  "true",
	}, nil, nil)
	_, _, err := svc.RegisterWithVerification(context.Background(), "user+gift@gmail.com", "password", "", "", "", "")
	require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
}

func TestAuthService_RegistrationEmailAliasSendCodePaths(t *testing.T) {
	for _, email := range []string{"user+gift@gmail.com", "mask@duck.com"} {
		t.Run(email, func(t *testing.T) {
			svc := newAuthService(&userRepoStub{}, map[string]string{SettingKeyRegistrationEnabled: "true"}, nil, nil)
			require.ErrorIs(t, svc.SendVerifyCode(context.Background(), email), ErrEmailAliasNotAllowed)
			_, err := svc.SendVerifyCodeAsync(context.Background(), email)
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
			_, err = svc.SendPendingOAuthVerifyCode(context.Background(), email)
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
		})
	}
}

func TestAuthService_RegistrationEmailAliasOAuthNewAccountPaths(t *testing.T) {
	for _, email := range []string{"user+gift@gmail.com", "mask@private.icloud.com"} {
		t.Run(email, func(t *testing.T) {
			repo := &userRepoStub{nextID: 19}
			svc := newAuthService(repo, map[string]string{SettingKeyRegistrationEnabled: "true"}, nil, nil)
			ctx := context.Background()
			_, _, err := svc.RegisterOAuthEmailAccount(ctx, email, "password", "123456", "", "github")
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
			_, _, err = svc.RegisterVerifiedOAuthEmailAccount(ctx, email, "password", "", "google")
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
			_, _, err = svc.LoginOrRegisterOAuth(ctx, email, "username")
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
			svc.refreshTokenCache = &refreshTokenCacheStub{}
			_, _, err = svc.LoginOrRegisterOAuthWithTokenPair(ctx, email, "username", "", "", "oidc")
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
			_, err = svc.createEmailOAuthUser(ctx, email, "username", "google", "", "")
			require.ErrorIs(t, err, ErrEmailAliasNotAllowed)
			require.Empty(t, repo.created)
		})
	}
}

func TestAuthService_RegistrationEmailAliasGuardsCannotBeSkipped(t *testing.T) {
	svc := &AuthService{userRepo: &userRepoStub{}}
	ctx := context.Background()
	require.ErrorIs(t, svc.validateRegistrationEmailQuota(ctx, "user+tag@gmail.com"), ErrEmailAliasNotAllowed)
	require.ErrorIs(t, svc.createUserWithRegistrationEmailGuard(ctx, &User{Email: "user+tag@gmail.com"}), ErrEmailAliasNotAllowed)
}

func TestAuthService_NewOAuthRegistrationEmailGuardsCanonicalInbox(t *testing.T) {
	ctx := context.Background()
	svc := &AuthService{userRepo: &userRepoStub{aliasExists: true}}
	require.ErrorIs(t, svc.validateNewOAuthRegistrationEmail(ctx, "first.last@googlemail.com"), ErrEmailExists)
	svc.userRepo = &userRepoStub{aliasErr: errors.New("database unavailable")}
	require.ErrorIs(t, svc.validateNewOAuthRegistrationEmail(ctx, "first.last@gmail.com"), ErrServiceUnavailable)
}
