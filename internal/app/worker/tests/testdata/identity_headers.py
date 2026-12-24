"""Writes identity_headers.json with the Python oracle (mistralai-agents 1.2.1).

Run from the repository root with the oracle venv:

    python internal/app/worker/tests/testdata/identity_headers.py

The completion identity of a Session's caller (SessionCompletionIdentity.for_caller), with and without the user's
training choice, a correlation id and compliance headers; the headers a shared worker's Session starts with
(SessionCaller.session_start_headers); and the band merge of a root Session (with_higher_band).
"""

import json
import pathlib
from uuid import UUID

from mistralai.vibe_agents import session_workflow as wire
from mistralai.vibe_agents.sdk.app.worker import customer_metadata, model_clients
from mistralai.vibe_agents.sdk.app.worker.shared_worker_caller import ExecutionCaller, SessionCaller

CUSTOMER = "11111111-1111-4111-8111-111111111111"
ORG = "22222222-2222-4222-8222-222222222222"
WS = "33333333-3333-4333-8333-333333333333"
USER = "44444444-4444-4444-8444-444444444444"


def principal(user: bool, org: bool = True) -> wire.Principal:
    return wire.Principal(customer_id=UUID(CUSTOMER), organization_id=UUID(ORG) if org else None,
                          workspace_id=UUID(WS), user_id=UUID(USER) if user else None)


identities = []
for user in (True, False):
    for training in (True, False):
        for correlation in (None, "unknown", "corr-1"):
            for compliance in (None, {"x-internal-capture-training-data-vibe": "false"}):
                identity = model_clients.SessionCompletionIdentity.for_caller(
                    principal(user), sends_user_training_choice=training, correlation_id=correlation,
                    compliance_headers=compliance)
                identities.append({"user": user, "training": training, "correlation": correlation,
                                   "compliance": compliance, "identity": identity.model_dump(mode="json")})

caller = ExecutionCaller(customer_id=UUID(CUSTOMER), organization_id=UUID(ORG), workspace_id=UUID(WS),
                         user_id=UUID(USER))
metadata = customer_metadata.CustomerMetadata(capture_training_data_vibe=True, no_log=False, internal=True)
start_headers = []
for customer, found in ((metadata, True), (metadata, None), (customer_metadata.UNKNOWN_CUSTOMER, False),
                        (customer_metadata.UNKNOWN_CUSTOMER, None), (customer_metadata.CustomerMetadata(), True)):
    for opted_out in (True, False):
        session_caller = SessionCaller(caller=caller, customer=customer, customer_record_found=found,
                                       user_opted_out_of_vibe=opted_out)
        start_headers.append({"customer": customer.model_dump(mode="json", exclude_none=True), "found": found,
                              "opted_out": opted_out, "headers": session_caller.session_start_headers()})

bands = []
for headers in ({}, {"x-internal-org-tier": "t1"}, {"x-internal-org-tier": "t5"}, {"x-internal-org-tier": "pending"},
                {"a": "b", "x-internal-org-tier": "t3"}):
    for band in (None, "t1", "t3", "t6", "godmode", "pending"):
        bands.append({"headers": headers, "band": band, "merged": customer_metadata.with_higher_band(headers, band)})

out = pathlib.Path(__file__).with_name("identity_headers.json")
out.write_text(json.dumps({"identities": identities, "start_headers": start_headers, "bands": bands}, indent=1) + "\n")
