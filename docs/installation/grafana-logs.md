# Logs in Grafana

You can send PullCue's log to [Grafana Loki](https://grafana.com/oss/loki/) and read it in Grafana, with a ready-made dashboard. This works with Grafana Cloud, which includes Loki, and with a Loki and a Grafana that you run yourself. It is optional.

![The dashboard with example data. A bar chart shows how many lines PullCue logged, coloured by severity. Below it are the lines, newest first. Each has its time, its severity and its message, and one that says "webhook failed" has the error beside it.](images/grafana-logs-dashboard.png)

PullCue does not send its log anywhere itself. [Grafana Alloy](https://grafana.com/docs/alloy/latest/), Grafana's collector, reads it and sends it on. The log names repositories, branches and people, and holds no secrets: see [Logs and metrics](../about/security.md#logs-and-metrics).

## 1. Write the log as JSON

The dashboard reads the severity and the other fields from JSON. PullCue writes text unless you change it.

<!-- tabs -->
- **Package.** Add this to `/etc/pullcue/settings.env`, and restart PullCue with `sudo systemctl restart pullcue`:

  ```
  PULLCUE_LOG_FORMAT=json
  ```

- **Tarball.** Add this to `settings.env`:

  ```
  PULLCUE_LOG_FORMAT=json
  ```

  Create a file for the log, which you can write and Alloy can read. Then start PullCue with its log going there:

  ```sh
  sudo install -o "$USER" -m 644 /dev/null /var/log/pullcue.log
  ./pullcue >> /var/log/pullcue.log 2>&1
  ```

  Every user of the machine can read this file. It grows without limit, so if you keep PullCue running this way, have `logrotate` shorten it, with its option `copytruncate`.

- **Container.** Add this to `settings.env` and [replace the container](container.md#changing-the-configuration-later):

  ```
  PULLCUE_LOG_FORMAT=json
  ```

- **Kubernetes.** The example `values.yaml` in [Deploy on Kubernetes](kubernetes.md#2-write-your-values) has this already. If yours does not, add the line under `settings` and run the `helm upgrade` command again:

  ```yaml
  settings:
    PULLCUE_LOG_FORMAT: json
  ```

<!-- /tabs -->

## 2. Find Loki's address

Alloy needs three values: an address, a user and a token.

**For Grafana Cloud,** you need the Admin role in the Cloud Portal:

1. Sign in to [grafana.com](https://grafana.com), open your stack, and select **Details** for Loki.
2. Note the URL and the **User**, which is a number. The address for Alloy is the URL with `/loki/api/v1/push` at the end, such as `https://logs-prod-012.grafana.net/loki/api/v1/push`.
3. In the section about sending data to Grafana Cloud, select **Generate now** to create the token. The **Generate now** beside **Password** is a different one: its token can only read.

**For your own Loki,** the address is Loki's own with `/loki/api/v1/push` at the end, such as `http://loki.example.com:3100/loki/api/v1/push`. If it asks for no sign-in, leave the user and the token empty in the next step.

## 3. Send the log with Alloy

If you already run Alloy, add only the blocks that read PullCue's log, and send them to the `loki.write` that you have. Keep the label `service_name="pullcue"`, because the dashboard finds the log by it. The same goes for any other collector.

<!-- tabs -->
- **Package.** [Install Alloy](https://grafana.com/docs/alloy/latest/set-up/install/linux/) on the same server. Replace `/etc/alloy/config.alloy` with this:

  ```alloy
  loki.source.journal "pullcue" {
    matches    = "_SYSTEMD_UNIT=pullcue.service"
    labels     = {service_name = "pullcue"}
    forward_to = [loki.write.default.receiver]
  }

  loki.write "default" {
    endpoint {
      url = sys.env("LOKI_URL")
      basic_auth {
        username = sys.env("LOKI_USER")
        password = sys.env("LOKI_TOKEN")
      }
    }
  }
  ```

  Add the three values to `/etc/default/alloy`, or to `/etc/sysconfig/alloy` on Fedora and Red Hat:

  ```
  LOKI_URL=https://logs-prod-012.grafana.net/loki/api/v1/push
  LOKI_USER=123456
  LOKI_TOKEN=glc_...
  ```

  Make that file readable only by root, let Alloy read the journal, and start it. On Fedora and Red Hat, use the other path in the first command:

  ```sh
  sudo chmod 600 /etc/default/alloy
  sudo usermod -aG adm,systemd-journal alloy
  sudo systemctl enable alloy
  sudo systemctl restart alloy
  ```

- **Tarball.** Do the same as for the package, with this block in place of `loki.source.journal`, and without the `usermod` command:

  ```alloy
  loki.source.file "pullcue" {
    targets    = [{__path__ = "/var/log/pullcue.log", service_name = "pullcue"}]
    forward_to = [loki.write.default.receiver]
  }
  ```

- **Container.** Save this as `config.alloy`:

  ```alloy
  discovery.docker "pullcue" {
    host = "unix:///var/run/docker.sock"
    filter {
      name   = "name"
      values = ["^/pullcue$"]
    }
  }

  loki.source.docker "pullcue" {
    host       = "unix:///var/run/docker.sock"
    targets    = discovery.docker.pullcue.targets
    labels     = {service_name = "pullcue"}
    forward_to = [loki.write.default.receiver]
  }

  loki.write "default" {
    endpoint {
      url = sys.env("LOKI_URL")
      basic_auth {
        username = sys.env("LOKI_USER")
        password = sys.env("LOKI_TOKEN")
      }
    }
  }
  ```

  Save the three values as `loki.env`, and make it readable only by you with `chmod 600 loki.env`:

  ```
  LOKI_URL=https://logs-prod-012.grafana.net/loki/api/v1/push
  LOKI_USER=123456
  LOKI_TOKEN=glc_...
  ```

  Then start Alloy on the same host:

  ```sh
  docker run -d --name alloy --restart unless-stopped \
    -v "$PWD/config.alloy:/etc/alloy/config.alloy:ro" \
    -v /var/run/docker.sock:/var/run/docker.sock \
    -v alloy-data:/var/lib/alloy/data \
    --env-file loki.env \
    grafana/alloy:latest
  ```

  Alloy reads the logs through Docker's socket, which gives it full control of Docker on that host.

- **Kubernetes.** If your cluster already sends the logs of its pods to Loki, you may need nothing more: see [If nothing arrives](#if-nothing-arrives). Otherwise, create a Secret with the three values:

  ```sh
  kubectl create namespace alloy

  kubectl -n alloy create secret generic loki \
    --from-literal=LOKI_URL=https://logs-prod-012.grafana.net/loki/api/v1/push \
    --from-literal=LOKI_USER=123456 \
    --from-literal=LOKI_TOKEN=glc_...
  ```

  Save this as `alloy-values.yaml`. It is for a PullCue in the namespace `pullcue`, and lets Alloy read the pods and logs of that namespace and nothing else:

  ```yaml
  controller:
    type: deployment
  rbac:
    namespaces: [pullcue]
    rules:
      - apiGroups: [""]
        resources: [pods, pods/log]
        verbs: [get, list, watch]
  alloy:
    envFrom:
      - secretRef:
          name: loki
    configMap:
      content: |
        discovery.kubernetes "pullcue" {
          role = "pod"
          namespaces {
            names = ["pullcue"]
          }
          selectors {
            role  = "pod"
            label = "app.kubernetes.io/name=pullcue"
          }
        }

        discovery.relabel "pullcue" {
          targets = discovery.kubernetes.pullcue.targets
          rule {
            target_label = "service_name"
            replacement  = "pullcue"
          }
          rule {
            source_labels = ["__meta_kubernetes_pod_name"]
            target_label  = "pod"
          }
        }

        loki.source.kubernetes "pullcue" {
          targets    = discovery.relabel.pullcue.output
          forward_to = [loki.write.default.receiver]
        }

        loki.write "default" {
          endpoint {
            url = sys.env("LOKI_URL")
            basic_auth {
              username = sys.env("LOKI_USER")
              password = sys.env("LOKI_TOKEN")
            }
          }
        }
  ```

  Then install Alloy with its Helm chart:

  ```sh
  helm repo add grafana https://grafana.github.io/helm-charts
  helm install alloy grafana/alloy --namespace alloy --values alloy-values.yaml
  ```

<!-- /tabs -->

## 4. Import the dashboard

1. Download [pullcue-logs-dashboard.json](grafana/pullcue-logs-dashboard.json). If your browser shows the file, save it from there. On GitHub, use the **Download raw file** button.
2. In Grafana, open **Dashboards**, click **New**, and choose **Import** or **Import dashboard**.
3. Upload the file, and click **Import**.
4. At the top of the dashboard, choose your Loki under **Data source**. In Grafana Cloud, its name usually starts with `grafanacloud-` and ends with `-logs`.

The dashboard is for Grafana 12 and later.

## Read the dashboard

- **Search** finds text anywhere in a line, in capitals or not. It takes the name of a repository, a GitHub login, or the ID of a webhook from **Recent Deliveries** in the GitHub App's settings.
- **Minimum severity** leaves out the lines that matter less. PullCue logs no `DEBUG` lines unless `PULLCUE_LOG_LEVEL` asks for them. **All** also shows lines that are not JSON, such as those of a crash, which the chart counts as `OTHER`.
- **Click a line** to see its other fields, such as the repository and the pull request.

After an upgrade of PullCue, import the file again to get the new version of the dashboard. Grafana then offers to replace the one you have, so save your own version under another name first.

## If nothing arrives

Open **Explore** in Grafana, choose your Loki and run `{service_name="pullcue"}` over the last hour. PullCue logs little when nothing happens, so restart it to be sure of some lines.

- **If that finds lines,** the dashboard has the wrong data source or time range.
- **If it finds nothing,** look for errors in Alloy's own log, such as a refused token. If another collector sends your logs, find PullCue's lines by a label that you know, and have the collector add `service_name="pullcue"` to them.
- **If every line is `OTHER`,** PullCue still writes text: see [step 1](#1-write-the-log-as-json).
