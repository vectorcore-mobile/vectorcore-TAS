#!/bin/sh
# Lets CGRateS tell the TAS a user's balance (USSD codes with {balance}): makes
# the attribute profile that the rule ims_balance needs. Run it once, on the
# CGRateS server. It changes no account; running it again does no harm.
API=${API:-http://127.0.0.1:2080/jsonrpc}
TENANT=${TENANT:-cgrates.org}
r=$(curl -s -m 10 -H 'Content-Type: application/json' "$API" -d '{"id":1,"method":"APIerSv2.SetAttributeProfile","params":[{
  "Tenant":"'"$TENANT"'","ID":"ATTR_BALANCE","Contexts":["*any"],"FilterIDs":["*string:~*req.Category:balance"],"Weight":10,
  "Attributes":[{"Path":"*req.MonBalance","Type":"*variable","Value":"~*accounts.<~*req.Account>.BalanceMap.*monetary.GetTotalValue"}]}]}')
case $r in
*'"error":null'*) echo "ok    ATTR_BALANCE" ;;
*) echo "FAILED ATTR_BALANCE: $r"; exit 1 ;;
esac
