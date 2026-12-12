## Argo CD Diff Preview

Summary:
```yaml
Modified (1):
± helm-source-override (+1|-1)
```

<details>
<summary>helm-source-override (application.yaml)</summary>
<br>

#### ConfigMap: default/helm-source-override
```diff
 apiVersion: v1
 data:
-  message: blue
+  message: purple
 kind: ConfigMap
 metadata:
   name: helm-source-override
   namespace: default
```
</details>

_Stats_:
[Applications: 2], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
