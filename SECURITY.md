# Security

modelwire's Go packages sit between programs and model APIs: they decode
requests and responses that come from outside, sign requests with the
caller's credentials, and send them on. Flaws there matter, so please
report them privately.

## Reporting a vulnerability

Use GitHub's private vulnerability reporting: the **Security** tab of this
repository, then **Report a vulnerability**. Please do not open a public
issue for a suspected vulnerability.

Include what you can of:

- the affected package (a dialect, `auth`, `upstream`, `attempt`, the
  catalog bundle, …) and version or commit;
- what an attacker needs (to send a request, to answer as an upstream, to
  supply a catalog or overlay) and what they gain;
- steps or a test that shows it.

You will get an acknowledgement, and we will work with you on a fix and on
when to disclose it.

## Scope

In scope: the Go packages and the tools in `cmd/`. For example: a crash,
a hang or unbounded memory on input from a client or an upstream; a
credential sent somewhere it should not go, written to a log or an
error, or signed wrongly; a request that reaches another host than the
one the caller chose.

Not vulnerabilities: a wrong fact in the catalog (a price, a limit, a
capability). Report those as ordinary issues, with the publisher's page
that states the correct value.
