# Contributor guidelines

## Confidentiality and language

Write repository content, tests, documentation, commits, and pull requests in English. Use neutral synthetic examples. Never include private app names, organization branding, internal identifiers, user or customer data, personal contact details, local paths, credentials, private endpoints, Terraform plans or state. Keep runtime configuration outside the repository. Use repository-relative paths in examples.

Use a verified GitHub noreply address in author, committer and sign-off metadata. Before committing, review staged files and metadata. Before pushing, scan all outgoing commits for secrets and deployment references, including deleted lines. If a check fails, stop and report only the type and location of the finding. Never print sensitive values.

Build distributable binaries with `go build -trimpath`. Inspect artifacts for local paths before publication. Keep private deployment scripts and configuration out of upstream pull requests.
