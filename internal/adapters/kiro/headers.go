package kiro

// Headers synthesizes the request headers for one account. The token-type
// rule is exact: map authMethod through the client table and omit the header
// when the mapped value is SSO_OIDC; social sends no header at all.
func Headers(account *Account, machineID string) map[string]string {
	headers := map[string]string{
		"Authorization":          "Bearer " + account.Token,
		"Content-Type":           "application/json",
		"Accept":                 Eventstream,
		"x-amzn-kiro-agent-mode": "vibe",
		"x-kiro-machineid":       machineID,
	}
	if account.ProfileARN != "" {
		headers["x-kiro-profile-arn"] = account.ProfileARN
	}
	if tokenType, ok := TokenTypes[account.AuthMethod]; ok && tokenType != "SSO_OIDC" {
		headers["x-kiro-token-type"] = tokenType
	}
	return headers
}

// Refreshable reports whether the gateway can renew this account on its own.
// Only social accounts carry a refreshToken the plain OAuth path can trade.
func Refreshable(account *Account) bool {
	if account.AuthMethod == SignInSocial {
		return account.Renewable()
	}
	return false
}

// SignInKind is the human label for the account page.
func SignInKind(account *Account) string {
	switch account.AuthMethod {
	case SignInSocial:
		if label, ok := SignInProviders[account.Provider]; ok {
			return label
		}
		return firstNonEmpty(account.Provider, "social")
	case SignInIDC:
		if label, ok := SignInProviders[account.Provider]; ok {
			return label
		}
		return "AWS IAM Identity Center"
	case SignInExternalIDP:
		return SignInProviders["ExternalIdp"]
	default:
		return firstNonEmpty(account.AuthMethod, "unknown")
	}
}
