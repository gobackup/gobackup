## Install HashiCorp Vault

GoBackup takes a snapshot of [Vault](https://developer.hashicorp.com/vault) through its HTTP API. The `vault` cli is only needed to run a server for local development.

```bash
brew install hashicorp/tap/vault
```

Snapshots only work with the integrated storage (raft), so the in-memory `vault server -dev` can't be used. Create a `vault.hcl`:

```hcl
storage "raft" {
  path    = "/tmp/vault-data"
  node_id = "node1"
}

listener "tcp" {
  address     = "127.0.0.1:8200"
  tls_disable = true
}

api_addr      = "http://127.0.0.1:8200"
cluster_addr  = "http://127.0.0.1:8201"
disable_mlock = true
```

Start the server, then initialize and unseal it in another terminal:

```bash
mkdir -p /tmp/vault-data
vault server -config=vault.hcl
```

```bash
export VAULT_ADDR=http://127.0.0.1:8200
vault operator init -key-shares=1 -key-threshold=1
vault operator unseal
```

## Create a token for the backup

The token only needs to read the snapshot path:

```bash
export VAULT_TOKEN=<root token>
vault policy write gobackup - <<EOF
path "sys/storage/raft/snapshot" {
  capabilities = ["read"]
}
EOF
export VAULT_TOKEN=$(vault token create -policy=gobackup -field=token)
```

## Start GoBackup in local for Vault

```bash
GO_ENV=dev go run main.go -- perform --config ./tests/vault.yml
```

## Restore

```bash
vault operator raft snapshot restore -force vault.snap
```

- `-force` is needed to restore into another cluster. After that, Vault must be unsealed with the unseal keys (or the auto-unseal key) of the **source** cluster. Without them the snapshot is useless, so keep them in a safe place outside of the backup.
- The `node_id` of the new server should be one of the source cluster. Otherwise recent Vault versions shut down with `node has been removed from the HA cluster`.
- The data in the snapshot is encrypted by Vault, but it is still recommended to enable `encrypt_with` in GoBackup.
