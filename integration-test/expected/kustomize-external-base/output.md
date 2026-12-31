## Argo CD Diff Preview

Summary:
```yaml
Modified (1):
± kustomize-external-base (+1|-1)
```

<details>
<summary>kustomize-external-base (application.yaml)</summary>
<br>

#### ConfigMap: default/prod-settings
```diff
 apiVersion: v1
 data:
-  color: blue
+  color: purple
 kind: ConfigMap
 metadata:
   name: prod-settings
   namespace: default
```
</details>

_Stats_:
[Applications: 2], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
