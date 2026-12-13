## Argo CD Diff Preview

Summary:
```yaml
Modified (1):
± generated-refactor-alpha (+1|-1)
```

<details>
<summary>generated-refactor-alpha (appset.yaml)</summary>
<br>

#### ConfigMap: default/alpha
```diff
 apiVersion: v1
 data:
-  value: unchanged
+  value: changed
 kind: ConfigMap
 metadata:
   name: alpha
   namespace: default
```
</details>

_Stats_:
[Applications: 2], [Full Run: Xs], [Rendering: Xs], [Cluster: Xs], [Argo CD: Xs]
