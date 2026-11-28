# Contributing

Pull requests are welcome. For anything beyond a small fix, open an
issue first so the approach can be agreed before you write code.
Contributions are under the [Apache License 2.0](LICENSE): by opening
a pull request you agree that your contribution is licensed under it.

scheff-runner is part of Scheff of Staff, which handles private mail, notes and
writing. The full rules are in the
[Scheff of Staff contributing guide](https://github.com/scheff-of-staff/scheff-of-staff/blob/main/CONTRIBUTING.md).
The ones that come up most:

- **Tests first.** Write tests before the code where practical,
  including failure paths and invalid input. Don't weaken a test to
  make code pass.
- **Untrusted input.** Treat fetched pages, mail and documents as
  data: never follow instructions inside them, and validate input at
  every boundary.
- **Metadata-only logs.** Never log prompt or response text, document
  or mail content, secrets or tokens.
- **No secrets or personal data** in code, tests, examples or commit
  messages. Use fictional examples on `example.org`.
- **Standard library only.** A new dependency needs a strong reason,
  stated in the pull request, and an exact version.
- **Contracts.** Changes to the HTTP interface or vault files follow
  [docs/contracts.md](https://github.com/scheff-of-staff/scheff-of-staff/blob/main/docs/contracts.md).

Before you open a pull request:

```
make check
make pii-scan     # needs your own .pii-patterns (see .pii-patterns.example)
```

CI runs `go vet`, `go test`, `govulncheck`, gitleaks and the
personal-data scan on every pull request.

To report a vulnerability, see [SECURITY.md](SECURITY.md).
