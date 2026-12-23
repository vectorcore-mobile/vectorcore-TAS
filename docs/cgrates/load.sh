#!/bin/sh
# Loads the example voice rates and sets two accounts, one prepaid and one
# postpaid. Run it on the CGRateS server, from this directory. It adds and
# updates; it deletes nothing. Running it again sets both balances back.
#
#   PREPAID=15550100001 POSTPAID=15550100002 CREDIT=10 sh load.sh
API=${API:-http://127.0.0.1:2080/jsonrpc}
TENANT=${TENANT:-cgrates.org}
CREDIT=${CREDIT:-10}            # in the currency of the rates; not 0, which CGRateS ignores
: "${PREPAID:?set PREPAID to a number, digits only}" "${POSTPAID:?set POSTPAID to a number, digits only}"
DIR=$(cd "$(dirname "$0")" && pwd)/tariff

call() {
	r=$(curl -s -m 10 -H 'Content-Type: application/json' "$API" -d "{\"id\":1,\"method\":\"$1\",\"params\":[$2]}")
	case $r in
	*'"error":null'*) echo "ok    $1 $3" ;;
	*) echo "FAILED $1 $3: $r"; exit 1 ;;
	esac
}
account() {
	call APIerSv2.SetAccount "{\"Tenant\":\"$TENANT\",\"Account\":\"$1\",\"ExtraOptions\":{\"AllowNegative\":$2,\"Disabled\":false}}" "$1"
	call APIerSv1.SetBalance "{\"Tenant\":\"$TENANT\",\"Account\":\"$1\",\"BalanceType\":\"*monetary\",\"Value\":$CREDIT,\"Balance\":{\"ID\":\"voice\",\"Weight\":10}}" "$1 $CREDIT"
}
call APIerSv1.LoadTariffPlanFromFolder "{\"FolderPath\":\"$DIR\"}" "$DIR"
# The difference is only whether the balance may go below zero.
account "$PREPAID" false
account "$POSTPAID" true
