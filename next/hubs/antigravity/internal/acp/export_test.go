package acp

// ReadRotatedRefreshToken returns the refresh token on disk when the subprocess rotated it away from baselineRT.
func ReadRotatedRefreshToken(homeDir, baselineRT string) string {
	return readDiskToken(homeDir).rotatedFrom(baselineRT)
}
