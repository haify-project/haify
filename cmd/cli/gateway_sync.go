package main

import (
	"fmt"

	v1 "github.com/haify-project/haify/api/proto/v1"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

func gatewaySync() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Sync gateway: a directory Mac, Windows and Linux machines keep a full local copy of",
		Long: `A sync gateway serves a directory on the resource's volume to haify-sync
clients on macOS, Windows and Linux. Each machine keeps a complete copy on its
own disk: it works on it at local speed, keeps working when it cannot reach
the cluster, and exchanges changes when it can. The gateway fails over with
the resource; clients reconnect on their own.`,
	}
	cmd.AddCommand(syncCreate(), syncClientCommand())
	return cmd
}

func syncCreate() *cobra.Command {
	var resource, serviceIP string
	var port int32
	cmd := &cobra.Command{
		Use:   "create --resource <name> --service-ip <ip/cidr>",
		Short: "Create a sync gateway over the resource's volume",
		RunE: func(cmd *cobra.Command, args []string) error {
			log := zap.L()
			log.Debug("syncCreate: running command", zap.String("resource", resource), zap.String("service_ip", serviceIP), zap.Int32("port", port))
			if resource == "" || serviceIP == "" {
				return fmt.Errorf("--resource and --service-ip are required")
			}
			c, err := newHaifyClient()
			if err != nil {
				return fmt.Errorf("failed to connect to controller: %w", err)
			}
			defer closeClient(c)
			resp, err := c.CreateSyncGateway(cmd.Context(), &v1.CreateSyncGatewayRequest{Resource: resource, ServiceIp: serviceIP, Port: port})
			if err != nil {
				log.Debug("syncCreate: CreateSyncGateway failed", zap.Error(err))
				return fmt.Errorf("failed to create sync gateway: %w", err)
			}
			if !resp.Success {
				return fmt.Errorf("failed to create sync gateway: %s", resp.Message)
			}
			fmt.Printf("✓ %s\n  URL:         %s\n  Certificate: %s\n  Config Path: %s\n", resp.Message, resp.Url, resp.Fingerprint, resp.ConfigPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&resource, "resource", "", "DRBD resource to serve")
	cmd.Flags().StringVar(&serviceIP, "service-ip", "", "Service IP in CIDR notation, e.g. 192.168.1.220/24")
	cmd.Flags().Int32Var(&port, "port", 0, "Port (default 3378)")
	return cmd
}

func syncClientCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "client", Short: "Machines allowed to sync with a running sync gateway"}
	var resource string
	cmd.PersistentFlags().StringVar(&resource, "resource", "", "Gateway resource")

	add := &cobra.Command{
		Use:   "add <machine> --resource <name>",
		Short: "Allow a machine and print the command it joins with (the token is shown once)",
		Args:  cobra.ExactArgs(1),
		RunE: smbRun(&resource, func(cmd *cobra.Command, c smbClient, args []string) error {
			resp, err := c.AddSyncClient(cmd.Context(), resource, args[0])
			if err != nil {
				return err
			}
			zap.L().Debug("syncClientCommand: client added", zap.String("client", args[0]), zap.Bool("has_token", resp.Token != ""))
			fmt.Printf("✓ %s\n\nOn %s, with haify-sync installed:\n\n", resp.Message, args[0])
			fmt.Printf("  haify-sync join <dir> --server %s \\\n      --fingerprint %s \\\n      --token %s\n", resp.Url, resp.Fingerprint, resp.Token)
			fmt.Printf("  haify-sync install <dir>\n\nThe token is not shown again; `client add` again replaces it.\n")
			return nil
		}, ""),
	}
	remove := &cobra.Command{
		Use:   "remove <machine> --resource <name>",
		Short: "Revoke a machine (its local copy stays, no longer synced)",
		Args:  cobra.ExactArgs(1),
		RunE: smbRun(&resource, func(cmd *cobra.Command, c smbClient, args []string) error {
			zap.L().Debug("syncClientCommand: removing client", zap.String("resource", resource), zap.String("client", args[0]))
			return c.RemoveSyncClient(cmd.Context(), resource, args[0])
		}, "client removed"),
	}
	list := &cobra.Command{
		Use:   "list --resource <name>",
		Short: "List machines, with the gateway's URL and certificate",
		RunE: smbRun(&resource, func(cmd *cobra.Command, c smbClient, _ []string) error {
			resp, err := c.ListSyncClients(cmd.Context(), resource)
			if err != nil {
				return err
			}
			fmt.Printf("URL:         %s\nCertificate: %s\n", resp.Url, resp.Fingerprint)
			for _, n := range resp.Clients {
				fmt.Println(n)
			}
			return nil
		}, ""),
	}
	cmd.AddCommand(add, remove, list)
	return cmd
}
