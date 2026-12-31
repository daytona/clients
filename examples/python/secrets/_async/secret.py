import asyncio
import time

from daytona import AsyncDaytona, CreateSandboxFromSnapshotParams, CreateSecretParams, UpdateSecretParams


async def main():
    async with AsyncDaytona() as daytona:
        # Create an organization secret. The plaintext value is stored encrypted and is
        # never returned by the API again. Use `hosts` to restrict HTTPS header substitution.
        # Omitted or empty `hosts` permit any HTTPS destination.
        secret_name = f"example-api-key-{int(time.time())}"
        secret = await daytona.secret.create(
            CreateSecretParams(
                name=secret_name,
                value="sk-ant-example-secret-value",
                description="Example secret created by the Daytona SDK",
                hosts=["api.anthropic.com"],
            )
        )
        print(f"Created secret '{secret.name}' (id: {secret.id})")
        # The injected env var holds this opaque placeholder, never the plaintext value.
        print(f"Injected placeholder: {secret.placeholder}")

        # List all secrets in the organization, following the pagination cursor page by page
        cursor = None
        while True:
            page = await daytona.secret.list(cursor=cursor, limit=100)
            for item in page.items:
                print(f"  - {item.name} (id: {item.id})")
            if page.next_cursor is None:
                break
            cursor = page.next_cursor
        print(f"Organization has {page.total} secret(s)")

        # Create a sandbox that mounts the secret as the env var ANTHROPIC_API_KEY.
        # The `secrets` map is {env_var_name: existing_secret_name}.
        sandbox = await daytona.create(
            CreateSandboxFromSnapshotParams(
                language="python",
                secrets={"ANTHROPIC_API_KEY": secret_name},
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
        response = await sandbox.process.exec("echo $ANTHROPIC_API_KEY")
        print(f"ANTHROPIC_API_KEY inside sandbox: {response.result.strip()}")

        # Rotate the secret value, keeping the same allowed host. Omitted fields are unchanged.
        updated = await daytona.secret.update(
            secret.id,
            UpdateSecretParams(value="sk-ant-rotated-value", hosts=["api.anthropic.com"]),
        )
        print(f"Updated secret '{updated.name}'; allowed hosts: {', '.join(updated.hosts)}")

        # Cleanup
        await daytona.delete(sandbox)
        await daytona.secret.delete(secret.id)
        print("Deleted sandbox and secret")


if __name__ == "__main__":
    asyncio.run(main())
