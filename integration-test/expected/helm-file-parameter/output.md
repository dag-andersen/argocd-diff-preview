## Argo CD Diff Preview

Summary:
```yaml
Modified (1):
± helm-file-parameter (+1|-1)
```

<details>
<summary>helm-file-parameter (application.yaml)</summary>
<br>

#### ConfigMap: default/helm-file-parameter
```diff
 apiVersion: v1
 data:
-  message: blue
+  message: purple
 kind: ConfigMap
 metadata:
   name: helm-file-parameter
   namespace: default
```
</details>

_Stats_:
[Applications: 2], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
