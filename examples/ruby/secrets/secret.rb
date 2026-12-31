# frozen_string_literal: true

require 'daytona'

daytona = Daytona::Daytona.new

# Create an organization secret. The plaintext value is stored encrypted and is
# never returned by the API again. Use `hosts` to restrict HTTPS header substitution.
# Omitted or empty `hosts` permit any HTTPS destination.
secret_name = "example-api-key-#{Time.now.to_i}"
secret = daytona.secret.create(
  secret_name,
  'sk-ant-example-secret-value',
  description: 'Example secret created by the Daytona SDK',
  hosts: ['api.anthropic.com']
)
puts "Created secret '#{secret.name}' (id: #{secret.id})"
# The injected env var holds this opaque placeholder, never the plaintext value.
puts "Injected placeholder: #{secret.placeholder}"

# List all secrets in the organization, following the pagination cursor page by page.
secrets = []
cursor = nil
loop do
  page = daytona.secret.list(cursor:, limit: 100)
  secrets.concat(page.items)
  cursor = page.next_cursor
  break if cursor.nil?
end
puts "Organization has #{secrets.length} secret(s)"

# Create a sandbox that mounts the secret as the env var ANTHROPIC_API_KEY.
# The `secrets` map is { env_var_name => existing_secret_name }.
sandbox = daytona.create(
  Daytona::CreateSandboxFromSnapshotParams.new(
    language: Daytona::CodeLanguage::PYTHON,
    secrets: { 'ANTHROPIC_API_KEY' => secret_name }
  )
)

# Inside the sandbox the env var holds the opaque placeholder, never the plaintext.
# Keep Daytona client credentials on the trusted host, not in the sandbox.
# The egress proxy substitutes placeholders only in HTTPS request headers, including
# HTTP Basic credentials containing the placeholder, to allowed hosts (here api.anthropic.com).
# Bodies and WebSocket frames keep literal placeholders. Plain HTTP header or URL
# placeholders are refused: HTTP 502 through the explicit proxy, or a dropped
# connection through the transparent proxy. On proxy-terminated connections,
# URL/query placeholders and disallowed-secret header placeholders return HTTP 502.
result = sandbox.process.exec(command: 'echo $ANTHROPIC_API_KEY')
puts "ANTHROPIC_API_KEY inside sandbox: #{result.result.strip}"

# Rotate the secret value, keeping the same allowed host. Omitted fields are unchanged.
updated = daytona.secret.update(secret.id, value: 'sk-ant-rotated-value', hosts: ['api.anthropic.com'])
puts "Updated secret '#{updated.name}'; allowed hosts: #{updated.hosts.join(', ')}"

# Cleanup
daytona.delete(sandbox)
daytona.secret.delete(secret.id)
puts 'Deleted sandbox and secret'
