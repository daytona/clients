## daytona login

Log in to Daytona

### Synopsis

Log in to Daytona with your browser or with an API key.

The browser login opens (and prints) a one-time sign-in link on localhost that sends
the browser on to the sign-in page. The login completes only in the browser that opened
the link first. Another process on this machine cannot complete the login, but it can
make it fail or wait; run the login again then. On a remote machine that your browser
cannot reach on localhost, use --api-key.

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
