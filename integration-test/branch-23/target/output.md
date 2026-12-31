## Argo CD Diff Preview

Summary:
```yaml
Modified (2):
± kustomize-component (+1|-1)
± kustomize-external-base (+1|-1)
```

<details>
<summary>kustomize-component (examples/kustomize-external-deps/component-app.yaml)</summary>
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

<details>
<summary>kustomize-external-base (examples/kustomize-external-deps/external-base-app.yaml)</summary>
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
[Applications: 4], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
