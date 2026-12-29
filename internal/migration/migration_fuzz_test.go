// SPDX-License-Identifier: AGPL-3.0-or-later

package migration

import (
	"testing"
)

func FuzzConvertLegacyCommandLine(f *testing.F) {
	seeds := []string{
		"",
		"builtin://check_dummy 0 OK",
		`/usr/bin/printf "%b" "Host" | /usr/bin/mail -s "Alert" ops@example.com`,
		`/usr/bin/grep err /var/log/mail.log | wc -l`,
		`/usr/lib/nagios/plugins/check_mailq -w 10 | grep mail`,
		`/usr/lib/nagios/plugins/check_snmp -H $HOSTADDRESS$ -v -C public -o 1.3.6.1.2.1.1.3.0`,
		`/usr/lib/nagios/plugins/check_snmp -H $HOSTADDRESS$ -P 3 -U user -o 1.3.6.1.2.1.1.3.0`,
		`/usr/lib/nagios/plugins/check_dns -H example.com -s 8.8.8.8`,
		`/usr/lib/nagios/plugins/check_nrpe -H $HOSTADDRESS$ -3 -c check_load`,
		`/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ --ssl=1.2 -u /health`,
		`/usr/lib/nagios/plugins/check_http -H`,
		`/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -s "foo \"bar\"\\"`,
		`/usr/lib/nagios/plugins/check_http -H $HOSTADDRESS$ -C 30,7`,
		`/usr/lib/nagios/plugins/check_tcp -H $HOSTADDRESS$ -p 5432`,
		`/usr/lib/nagios/plugins/check_ping -H $HOSTADDRESS$ -w 100,20% -c 500,60% -p 5`,
		`/usr/lib/nagios/plugins/check_ssl_cert -H example.com -p 443 -w 30 -c 7`,
		`/usr/lib/nagios/plugins/check_dummy 0 "OK"`,
		`/opt/custom/check.sh -x 1`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, cmdLine string) {
		if len(cmdLine) > 4096 {
			return
		}
		_, _, _ = convertLegacyCommandLine("command:fuzz", cmdLine)
	})
}
