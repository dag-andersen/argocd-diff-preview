## Argo CD Diff Preview

Summary:
```yaml
Modified (1):
± kustomize-component (+1|-1)
```

<details>
<summary>kustomize-component (application.yaml)</summary>
<br>

#### ConfigMap: default/settings
```diff
 apiVersion: v1
 data:
   color: blue
 kind: ConfigMap
 metadata:
   labels:
-    monitoring: v1
+    monitoring: v2
   name: settings
   namespace: default
```
</details>

_Stats_:
[Applications: 2], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
