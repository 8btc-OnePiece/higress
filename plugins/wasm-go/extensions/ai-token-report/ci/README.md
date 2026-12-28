# Test release for ai-token-report

The Jenkins job APP/higress-ai-token-report-test builds one image per deploy from COMMIT_SHA. Run preflight first with the same full commit and live image digests. Supply immutable OCI URLs from the configured repository. Do not rely on historical defaults.

| REPORT_TARGET | Expected current image | Restore image for rollback |
| --- | --- | --- |
| general (default) | EXPECTED_URL | ROLLBACK_URL |
| matpool | MATPOOL_EXPECTED_URL | MATPOOL_ROLLBACK_URL |
| both | Both expected URLs | Both rollback URLs |

Select ACTION=deploy to update only the selected URLs. Check evidence/previous-urls.json and evidence/deployed-urls.json, gateway readiness and reporting behavior. For ACTION=rollback, supply the live digests as expected URLs and the previous digests as restore URLs. Rollback skips the build. Updates are sequential. On failure the job attempts to restore changed URLs only if they still match the deployed digest. Inspect each resource on conflict before retrying.

## Maintaining the inline job

Run python3 -B -m unittest test_targets in this directory. Render Jenkinsfile.test.in with the approved test job's API endpoint, repository, registry host, credential IDs (KUBE and REGISTRY_CREDS), DEFAULT_SHA and DEFAULT_URL. Replace the entire @@GUARD@@ line with targets.py from this reviewed revision. Keep the guard embedded in the job so that deployment operations never execute a guard supplied by the build commit. Review the diff against the live inline script, preserve the sandbox and concurrent build exclusion, and verify the saved script before preflight. Never use the production job for this template.
