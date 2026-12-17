**`.v0`: credentials set in code or the environment win over `.env` files** —
with the 0.242.0 bundle, `.v0` (Python and TypeScript) resolves its
credential as one unit from the first source that has one: the root
configuration (`api_key` / `jwt_token`, `apiKey` / `jwtToken`), then the
process environment, then `.env.local` / `.env` in the working directory. A
dotenv file is read only when neither of the first two sets an API key or a
JWT, and the API key and the JWT are never taken from different sources.
Before, each variable was looked up on its own, so a `DAYTONA_JWT_TOKEN`
exported in the environment lost to a different `DAYTONA_API_KEY` in `.env`;
it now wins. `DAYTONA_ORGANIZATION_ID` is read from a dotenv file only when the
credential also comes from those files: with the credential in code or in the
environment, set the organization there too.
