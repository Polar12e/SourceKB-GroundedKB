# 系统测试

`make test-system` 在独立端口启动 gateway、retrieval、agent 和 model-gateway。测试使用合成语料与抽取式模式，覆盖健康检查、检索、过滤、读页、引用、拒答和 HTTP 错误契约。

```bash
make test-system
```

用例在 [cases.json](cases.json)，断言由 [run_system.py](run_system.py) 运行。启动和清理由 [本地栈启动器](../../scripts/local_stack.py) 管理。报告默认写入 `eval-results/system.md`，测试失败时命令返回非零。

默认端口为 `18080`、`18081`、`18083`、`18084`。可以用 `E2E_GATEWAY_PORT` 等环境变量覆盖，启动器和 runner 会使用同一组端口。
