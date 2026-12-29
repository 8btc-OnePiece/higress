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

## Production Matpool promotion

Use a separate sandboxed inline Pipeline named APP/higress-ai-token-report-matpool-prod. Leave the general and test jobs unchanged. Render Jenkinsfile.matpool-prod.in with the approved production API endpoint and kubeconfig credential ID from the production reporter job. Embed matpool_prod.py at @@GUARD@@ from the reviewed revision. Validate the rendered Pipeline and check the saved script before use. The agent needs kubectl and Python 3. No build input selects the target, registry, source, or image.

1. Run python3 -B -m unittest in this directory. Verify the pinned digest and source against PREF build 18 and confirm the previous digest from production. Coordinate with the general reporter operator to avoid concurrent releases.
2. Run preflight. Check evidence/before.json against both live resources. Verify account readiness, pause affected traffic and drain in-flight requests before promotion.
3. Set ACTION=promote, EXPECTED_VERSION to the reviewed ope12886-report resourceVersion and CONFIRM_PRODUCTION=true. Only the dedicated URL can change. Compare evidence/after.json with both resources. Verify the active filter digest and coverage on each gateway and the billing behavior before allowing traffic. Deployment readiness alone does not prove filter propagation.
4. On failure, check current state before retrying. Failed verification attempts to restore a promotion only while its version and digest still match. A lost patch response or a concurrent edit requires inspection. For explicit recovery, preflight again and use ACTION=rollback with the new dedicated resourceVersion and confirmation. Recheck both gateways. A failed rollback never reapplies the promoted digest.
