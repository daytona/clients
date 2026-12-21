## daytona login

Log in to Daytona

### Synopsis

Log in to Daytona with your browser or with an API key.

The browser login opens (and prints) a one-time sign-in link on localhost that sends
the browser on to the sign-in page. The login can be completed only with the cookie that
the link gives to the first client that opens it; if the link is opened again without
that cookie, the login stops and saves nothing. On Linux, where the system's socket
tables can be read, requests from another user's process are refused (root, and the
user who ran sudo, are allowed; a request the tables do not list relies on the cookie
alone). Another process
can still make the login fail or wait; run the login again then, or use --api-key. On a
remote machine that your browser cannot reach on localhost, use --api-key.

```
daytona login [flags]
```

### Options

```
      --api-key string   API key to use for authentication
```

### Options inherited from parent commands

```
      --help   help for daytona
```

### SEE ALSO

* [daytona](daytona.md)  - Daytona CLI
