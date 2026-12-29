package acp

// ReadRotatedRefreshToken returns the refresh token on disk when the subprocess rotated it away from baselineRT.
func ReadRotatedRefreshToken(homeDir, baselineRT string) string {
	rot, _ := readOAuthTokenState(homeDir, baselineRT)
	return rot
}
