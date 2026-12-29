export interface AdminUser {
  id: number
  username: string
  role: string
}

export interface LoginResponse {
  token: string
  user?: AdminUser
}

export interface ManagementApiKey {
  id: number
  name: string
  kind: string
  key_prefix: string
  api_key: string
  status: string
  last_used_at: string | null
  created_at: string
}

export interface CreateApiKeyResult {
  id: number
  name: string
  key_prefix: string
  api_key: string
  created_at: string
}
