# Grafana dashboard

PullCue has a ready-made dashboard for [Grafana](https://grafana.com). It draws PullCue's [metrics for Prometheus](metrics.md), and works in Grafana Cloud and in a Grafana that you run yourself. It is optional. For PullCue's log there is [another dashboard](grafana-logs.md).

![The dashboard with example data. A row of boxes says that PullCue is connected to Slack, when it last caught up with GitHub, how many notifications it sent and how many webhooks failed. Below them are graphs of notifications, webhooks, calls to Slack and GitHub, response times and memory. One bar of the calls to Slack is red, where Slack did not answer.](images/grafana-dashboard.png)

## Before you start

- **Turn the metrics on,** and have Prometheus read them. [Metrics for Prometheus](metrics.md) has both steps.
- **Add that Prometheus to Grafana as a data source,** if it is not there yet.
- **For Grafana Cloud,** run a collector where it can reach PullCue's metrics port, such as [Grafana Alloy](https://grafana.com/docs/alloy/latest/collect/prometheus-metrics/). It reads the metrics and sends them to Grafana Cloud, so the port does not have to be open to the internet.

Have the metrics read at least once every 2 minutes, because the shortest bars on the dashboard cover 5 minutes. The examples in [Metrics for Prometheus](metrics.md#have-prometheus-read-them) read them every 30 seconds.

## Import the dashboard

1. Download [pullcue-dashboard.json](grafana/pullcue-dashboard.json). If your browser shows the file, save it from there. On GitHub, use the **Download raw file** button.
2. In Grafana, open **Dashboards**, click **New**, and choose **Import** or **Import dashboard**.
3. Upload the file, and click **Import**.
4. At the top of the dashboard, choose your Prometheus under **Data source**. In Grafana Cloud, its name usually starts with `grafanacloud-` and ends with `-prom`.

The boxes at the top fill in as soon as the metrics arrive. A new install has little to draw at first: the graphs fill in as pull requests change.

If the boxes say "No data", open **Explore** in Grafana, choose the same data source and run `pullcue_build_info`. If that finds nothing either, the metrics are not reaching Grafana.

## Read the dashboard

Hold the pointer over the **i** beside a title to see what is counted, what each colour means and what is normal.

- **Each bar is a total,** not a rate. A bar of 6 in **Calls to Slack** means 6 calls in the time that the bar covers. That is 5 minutes when you look at the last hour, and about 20 minutes when you look at the last 24 hours.
- **Several copies of PullCue** are added up. **Slack connection** says "Not connected" if any one of them is not, and **Memory** has a line for each.
- **Several deployments of PullCue** in one Prometheus are told apart by **Job**, at the top. It is the name that your Prometheus gives to what it reads.

## Change or update it

The dashboard is yours to change. After an upgrade of PullCue, import the file again to get the new version of the dashboard. Grafana then offers to replace the one you have, so save your own version under another name first.
