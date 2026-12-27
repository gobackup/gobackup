package storage

import (
	"strings"
	"testing"

	"github.com/longbridgeapp/assert"
	"github.com/spf13/viper"
)

func Test_Azure_open(t *testing.T) {
	viper := viper.New()
	viper.Set("tenant_id", "tenant-xxx")
	viper.Set("client_id", "client-xxx")
	viper.Set("client_secret", "client-secret-xxx")

	viper.Set("timeout", 20)

	s := Azure{}
	s.viper = viper

	viper.Set("bucket", "hello")

	assert.Nil(t, s.open())
	assert.Equal(t, "https://hello.blob.core.windows.net", s.getBucketURL())
	assert.Equal(t, "gobackup", s.container)
	assert.Equal(t, "hello", s.account)
	assert.Equal(t, 20, s.timeout.Seconds())

	assert.Equal(t, "https://hello.blob.core.windows.net", s.client.URL())

	viper.Set("container", "my-container")
	viper.Set("account", "hello1")
	assert.Nil(t, s.open())
	assert.Equal(t, "hello1", s.account)
	assert.Equal(t, "https://hello1.blob.core.windows.net", s.getBucketURL())
	assert.Equal(t, "my-container", s.container)
}

func Test_Azure_open_with_SAS(t *testing.T) {
	v := viper.New()
	v.Set("account", "hello")
	v.Set("container", "backups")
	v.Set("sas", "?sv=2022-11-02&ss=b&srt=sco&sp=rwdlac&sig=example")

	s := Azure{}
	s.viper = v

	assert.Nil(t, s.open())
	assert.Equal(t, "hello", s.account)
	assert.Equal(t, "backups", s.container)
	assert.True(t, strings.HasPrefix(s.client.URL(), "https://hello.blob.core.windows.net"))
	assert.True(t, strings.Contains(s.client.URL(), "sv=2022-11-02"))
	assert.False(t, strings.Contains(s.client.URL(), "??"))
}

func Test_Azure_open_with_account_sas_alias(t *testing.T) {
	v := viper.New()
	v.Set("account", "hello")
	v.Set("account_sas", "sv=2022-11-02&ss=b&sig=example")

	s := Azure{}
	s.viper = v

	assert.Nil(t, s.open())
	assert.True(t, strings.Contains(s.client.URL(), "sig=example"))
}

func Test_Azure_open_missing_auth(t *testing.T) {
	v := viper.New()
	v.Set("account", "hello")

	s := Azure{}
	s.viper = v

	err := s.open()
	assert.NotNil(t, err)
	assert.True(t, strings.Contains(err.Error(), "Azure auth required"))
}
