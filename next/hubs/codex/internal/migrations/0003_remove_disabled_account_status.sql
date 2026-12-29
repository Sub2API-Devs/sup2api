UPDATE gpt_accounts
SET status = 'active',
    status_reason = '',
    updated_at = NOW()
WHERE LOWER(BTRIM(status)) = 'disabled';
