#!/usr/bin/env bash
# End-to-end smoke test of a RUNNING Helpdesk AI API: auth, roles, tickets, messages,
# knowledge base, AI triage + draft review, analytics. Prints PASS/FAIL per check.
#
#   ADMIN_EMAIL=admin@helpdesk.local ADMIN_PASSWORD=... scripts/smoke.sh [http://localhost:8081]
#
# Needs: curl, jq. Safe to run repeatedly: it creates users/tickets with unique emails and
# leaves them behind, so use a development database. AI checks adapt to the model: if triage
# ends as "failed" (e.g. Ollama is down) the draft checks are reported as SKIP.
# AI_WAIT_SECONDS (default 180) is how long to wait for triage on slow CPUs.
set -u
BASE=${1:-http://localhost:8081}
API=$BASE/api/v1
: "${ADMIN_EMAIL:?set ADMIN_EMAIL}" "${ADMIN_PASSWORD:?set ADMIN_PASSWORD}"
AI_WAIT=${AI_WAIT_SECONDS:-180}
RUN=$(date +%s)
PASS=0; FAIL=0; SKIP=0

j()    { curl -s -H 'Content-Type: application/json' "$@"; }
code() { curl -s -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' "$@"; }
check() { # name expected actual
  if [ "$2" == "$3" ]; then echo "PASS  $1"; PASS=$((PASS+1)); else echo "FAIL  $1 (expected '$2', got '$3')"; FAIL=$((FAIL+1)); fi
}
skip() { echo "SKIP  $1"; SKIP=$((SKIP+1)); }
# The API limits login/register/refresh to 20 requests per minute per IP. If we hit that (429),
# wait for the window to reset instead of failing every later check.
login() {
  local out status try
  for try in 1 2 3 4; do
    out=$(curl -s -w '\n%{http_code}' -X POST $API/auth/login -H 'Content-Type: application/json' \
      -d "$(jq -nc --arg e "$1" --arg p "$2" '{email:$e,password:$p}')")
    status=${out##*$'\n'}
    if [ "$status" == 429 ]; then echo "(rate limited, waiting 30s)" >&2; sleep 30; continue; fi
    echo "${out%$'\n'*}" | jq -r '.tokens.access_token // empty'; return
  done
}
register() { # json-body -> response body; waits out rate limits like login()
  local out status try
  for try in 1 2 3 4; do
    out=$(curl -s -w '\n%{http_code}' -X POST $API/auth/register -H 'Content-Type: application/json' -d "$1")
    status=${out##*$'\n'}
    if [ "$status" == 429 ]; then echo "(rate limited, waiting 30s)" >&2; sleep 30; continue; fi
    echo "${out%$'\n'*}"; return
  done
}
wait_triage() { # ticket-id token -> done|failed|<other on timeout>
  local s deadline=$((SECONDS+AI_WAIT))
  while [ $SECONDS -lt $deadline ]; do
    s=$(j "$API/tickets/$1" -H "Authorization: Bearer ${2:-}" | jq -r .ticket.triage_status)
    case $s in done|failed) echo "$s"; return;; esac; sleep 3
  done; echo "$s"
}

echo "== Health"
check "healthz"  200 "$(code $BASE/healthz)"
check "readyz"   200 "$(code $BASE/readyz)"

echo "== Auth & roles"
ADMIN=$(login "$ADMIN_EMAIL" "$ADMIN_PASSWORD")
check "admin login" true "$([ -n "$ADMIN" ] && echo true || echo false)"
[ -z "$ADMIN" ] && { echo "cannot continue without an admin token"; exit 1; }
check "wrong password -> 401" 401 "$(code -X POST $API/auth/login -d "{\"email\":\"$ADMIN_EMAIL\",\"password\":\"wrong-password\"}")"
ASHA_E="asha.$RUN@example.com"; BOB_E="bob.$RUN@example.com"; SAM_E="sam.$RUN@example.com"
register "{\"name\":\"Asha\",\"email\":\"$ASHA_E\",\"password\":\"password123\"}" >/dev/null
register "{\"name\":\"Bob\",\"email\":\"$BOB_E\",\"password\":\"password123\"}" >/dev/null
SAM_ID=$(register "{\"name\":\"Sam\",\"email\":\"$SAM_E\",\"password\":\"password123\"}" | jq .user.id)
check "duplicate email -> 409" 409 "$(code -X POST $API/auth/register -d "{\"name\":\"X\",\"email\":\"$SAM_E\",\"password\":\"password123\"}")"
check "short password -> 400"  400 "$(code -X POST $API/auth/register -d '{"name":"X","email":"x@example.com","password":"short"}')"
check "promote Sam to staff"   staff "$(j -X PATCH $API/admin/users/$SAM_ID/role -H "Authorization: Bearer $ADMIN" -d '{"role":"staff"}' | jq -r .user.role)"
ASHA=$(login $ASHA_E password123); BOB=$(login $BOB_E password123); SAM=$(login $SAM_E password123)
for who in ASHA BOB SAM; do [ -n "${!who}" ] || { echo "FAIL  could not log in $who; aborting"; exit 1; }; done
check "no token -> 401"                    401 "$(code $API/tickets)"
check "customer on admin route -> 403"     403 "$(code $API/admin/users -H "Authorization: Bearer $ASHA")"
check "customer on admin stats -> 403"     403 "$(code $API/admin/stats -H "Authorization: Bearer $ASHA")"
check "staff on admin stats -> 403"        403 "$(code $API/admin/stats -H "Authorization: Bearer $SAM")"
RT=$(register "{\"name\":\"Rita\",\"email\":\"rita.$RUN@example.com\",\"password\":\"password123\"}" | jq -r .tokens.refresh_token)
check "refresh token is not an access token" 401 "$(code $API/auth/me -H "Authorization: Bearer $RT")"
check "oversized body -> 413" 413 "$(head -c 2097152 /dev/zero | tr '\0' 'x' | curl -s -o /dev/null -w '%{http_code}' -X POST $API/auth/login -H 'Content-Type: application/json' --data-binary @-)"

echo "== Knowledge base"
check "admin creates article"        201 "$(code -X POST $API/kb -H "Authorization: Bearer $ADMIN" -d '{"title":"Password reset emails","body":"Reset emails can take 10 minutes and often land in spam."}')"
check "customer cannot create"       403 "$(code -X POST $API/kb -H "Authorization: Bearer $ASHA" -d '{"title":"abc","body":"x"}')"
check "customer can search"          true "$(j "$API/kb?q=password+reset" -H "Authorization: Bearer $ASHA" | jq '.total >= 1')"

echo "== Tickets"
CREATE=$(j -X POST $API/tickets -H "Authorization: Bearer $ASHA" -d '{"subject":"Password reset problem","body":"I am not receiving the password reset email."}')
TID=$(echo "$CREATE" | jq .ticket.id)
check "create ticket (open)"                open "$(echo "$CREATE" | jq -r .ticket.status)"
check "customer does not see triage_status" null "$(echo "$CREATE" | jq -r '.ticket.triage_status // "null"')"
check "staff cannot create tickets -> 403"  403 "$(code -X POST $API/tickets -H "Authorization: Bearer $SAM" -d '{"subject":"abc","body":"x"}')"
check "other customer gets 404"             404 "$(code $API/tickets/$TID -H "Authorization: Bearer $BOB")"
check "other customer's list is empty"      0 "$(j $API/tickets -H "Authorization: Bearer $BOB" | jq .total)"
check "customer cannot patch -> 403"        403 "$(code -X PATCH $API/tickets/$TID -H "Authorization: Bearer $ASHA" -d '{"priority":"high"}')"

echo "== AI triage & draft review (waiting up to ${AI_WAIT}s)"
TRIAGE=$(wait_triage "$TID" "$SAM")
check "ticket not changed by the AI" other "$(j $API/tickets/$TID -H "Authorization: Bearer $SAM" | jq -r .ticket.category)"
check "AI never posts to the customer" 0 "$(j $API/tickets/$TID/messages -H "Authorization: Bearer $ASHA" | jq '.messages|length')"
check "customer cannot see drafts -> 404" 404 "$(code $API/tickets/$TID/drafts -H "Authorization: Bearer $ASHA")"
if [ "$TRIAGE" == done ]; then
  DID=$(j $API/tickets/$TID/drafts -H "Authorization: Bearer $SAM" | jq '.drafts[0].id')
  check "draft is pending_review" pending_review "$(j $API/drafts/$DID -H "Authorization: Bearer $SAM" | jq -r .draft.status)"
  check "customer cannot approve -> 404" 404 "$(code -X POST $API/drafts/$DID/approve -H "Authorization: Bearer $ASHA")"
  APPROVE=$(j -X POST $API/drafts/$DID/approve -H "Authorization: Bearer $SAM" -d '{"reply":"Hi Asha, I have resent the email. Please check spam too."}')
  check "approve with edited reply"   approved "$(echo "$APPROVE" | jq -r .draft.status)"
  check "message uses the edited text" "Hi Asha, I have resent the email. Please check spam too." "$(echo "$APPROVE" | jq -r .message.body)"
  check "message authored by staff"   staff "$(echo "$APPROVE" | jq -r .message.author.role)"
  check "first_reply_at set"          true "$(echo "$APPROVE" | jq '.ticket.first_reply_at != null')"
  check "second approval -> 409"      409 "$(code -X POST $API/drafts/$DID/approve -H "Authorization: Bearer $SAM")"
  check "customer sees the reply"     1 "$(j $API/tickets/$TID/messages -H "Authorization: Bearer $ASHA" | jq '.messages|length')"
else
  skip "AI triage ended as '$TRIAGE' (Ollama down/slow or output rejected): draft checks skipped"
  check "failed triage leaves no draft" 0 "$(j $API/tickets/$TID/drafts -H "Authorization: Bearer $SAM" | jq '.drafts|length')"
  j -X POST $API/tickets/$TID/messages -H "Authorization: Bearer $SAM" -d '{"body":"Hi Asha, looking into it."}' >/dev/null
fi

echo "== Messages & lifecycle"
check "internal note by staff"          201 "$(code -X POST $API/tickets/$TID/messages -H "Authorization: Bearer $SAM" -d '{"body":"Checking mail logs","internal":true}')"
check "customer cannot post internal"   403 "$(code -X POST $API/tickets/$TID/messages -H "Authorization: Bearer $ASHA" -d '{"body":"x","internal":true}')"
VISIBLE=$(j $API/tickets/$TID/messages -H "Authorization: Bearer $ASHA" | jq '[.messages[]|select(.internal)]|length')
check "customer never sees internal notes" 0 "$VISIBLE"
check "staff resolves"                  resolved "$(j -X PATCH $API/tickets/$TID -H "Authorization: Bearer $SAM" -d '{"status":"resolved"}' | jq -r .ticket.status)"
j -X POST $API/tickets/$TID/messages -H "Authorization: Bearer $ASHA" -d '{"body":"Still nothing."}' >/dev/null
check "customer reply reopens ticket"   open "$(j $API/tickets/$TID -H "Authorization: Bearer $ASHA" | jq -r .ticket.status)"
check "other customer cannot close"     404 "$(code -X POST $API/tickets/$TID/close -H "Authorization: Bearer $BOB")"
check "owner closes ticket"             closed "$(j -X POST $API/tickets/$TID/close -H "Authorization: Bearer $ASHA" | jq -r .ticket.status)"
check "reply to closed ticket -> 409"   409 "$(code -X POST $API/tickets/$TID/messages -H "Authorization: Bearer $ASHA" -d '{"body":"hello?"}')"
check "re-triage closed ticket -> 409"  409 "$(code -X POST $API/tickets/$TID/triage -H "Authorization: Bearer $SAM")"

echo "== Analytics"
STATS=$(j $API/admin/stats -H "Authorization: Bearer $ADMIN")
check "stats: tickets.total >= 1"       true "$(echo "$STATS" | jq '.stats.tickets.total >= 1')"
check "stats: all four statuses present" 4 "$(echo "$STATS" | jq '.stats.tickets.by_status|length')"
check "stats: three roles present"      3 "$(echo "$STATS" | jq '.stats.users|length')"

echo
echo "RESULT: $PASS passed, $FAIL failed, $SKIP skipped"
[ $FAIL -eq 0 ]
