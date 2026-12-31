## Argo CD Diff Preview

Summary:
```yaml
Modified (1):
± helm-mixed-value-files (+1|-1)
```

<details>
<summary>helm-mixed-value-files (application.yaml)</summary>
<br>

#### ConfigMap: default/helm-mixed-value-files
```diff
 apiVersion: v1
 data:
   common: from-local-ref
-  message: blue
+  message: purple
 kind: ConfigMap
 metadata:
   name: helm-mixed-value-files
   namespace: default
```
</details>

_Stats_:
[Applications: 2], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
