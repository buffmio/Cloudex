// Copyright 2026 buffmio
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package cloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	awsSDK "github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/credentials/stscreds"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/cloudwatch"
	"github.com/aws/aws-sdk-go/service/ec2"
	"github.com/aws/aws-sdk-go/service/pricing/pricingiface"
	"yunion.io/x/cloudmux/pkg/cloudprovider"
	"yunion.io/x/cloudmux/pkg/multicloud/aws"
)

type awsRegionAdapter struct {
	region          *aws.SRegion
	regionID        string
	spec            AccountSpec
	pricingClientFn func() (pricingiface.PricingAPI, error)
}

var _ RegionAdapter = (*awsRegionAdapter)(nil)

func awsTagsMap(t *aws.AwsTags) map[string]string {
	if t == nil {
		return nil
	}
	m, err := t.GetTags()
	if err != nil || len(m) == 0 {
		return nil
	}
	return m
}

func mapAWSInstance(regionID string, inst aws.SInstance) CloudVM {
	rawDisks := make([]string, 0, len(inst.BlockDeviceMappings))
	for _, bdm := range inst.BlockDeviceMappings {
		rawDisks = appendUniqueString(rawDisks, bdm.Ebs.VolumeId)
	}

	var privateIPs, publicIPs, secGroupIDs []string
	privateIPs = appendUniqueString(privateIPs, inst.PrivateIpAddress)
	publicIPs = appendUniqueString(publicIPs, inst.PublicIpAddress)

	vpcID := strings.TrimSpace(inst.VpcId)
	subnetID := strings.TrimSpace(inst.SubnetId)

	for _, nic := range inst.NetworkInterfaces {
		if vpcID == "" {
			vpcID = strings.TrimSpace(nic.VpcId)
		}
		if subnetID == "" {
			subnetID = strings.TrimSpace(nic.SubnetId)
		}
		privateIPs = appendUniqueString(privateIPs, nic.PrivateIpAddress)
		for _, p := range nic.PrivateIpAddressesSet {
			privateIPs = appendUniqueString(privateIPs, p.PrivateIpAddress)
		}
		publicIPs = appendUniqueString(publicIPs, nic.Association.PublicIp)
		for _, sg := range nic.GroupSet {
			secGroupIDs = appendUniqueString(secGroupIDs, sg.GroupId)
		}
	}
	for _, sg := range inst.SecurityGroups {
		secGroupIDs = appendUniqueString(secGroupIDs, sg.GroupId)
	}

	status := normalizeVMStatus(inst.State.Name)
	osType := "linux"
	if strings.EqualFold(inst.Platform, "windows") {
		osType = "windows"
	}
	billingType := "postpaid"
	if strings.EqualFold(inst.InstanceLifecycle, "spot") {
		billingType = "spot"
	}
	var launchedAt *time.Time
	if !inst.LaunchTime.IsZero() {
		t := inst.LaunchTime
		launchedAt = &t
	}

	vcpu := inst.CpuOptions.CoreCount * inst.CpuOptions.ThreadsPerCore

	return CloudVM{
		ExternalID:       inst.InstanceId,
		RegionID:         regionID,
		ZoneID:           inst.Placement.AvailabilityZone,
		Name:             inst.GetName(),
		Status:           status,
		PowerState:       vmPowerStateFromStatus(status),
		InstanceType:     inst.InstanceType,
		VCPU:             vcpu,
		OSType:           osType,
		OSName:           inst.Platform,
		ImageID:          inst.ImageId,
		VpcExternalID:    vpcID,
		SubnetExternalID: subnetID,
		BillingType:      billingType,
		LaunchedAt:       launchedAt,
		RawDiskIDs:       rawDisks,
		RawPrivateIPs:    privateIPs,
		RawPublicIPs:     publicIPs,
		RawSecGroupIDs:   secGroupIDs,
		Tags:             awsTagsMap(&inst.AwsTags),
		Metadata: map[string]any{
			"root_device_name": inst.RootDeviceName,
			"architecture":     inst.Architecture,
			"key_name":         inst.KeyName,
			"lifecycle":        inst.InstanceLifecycle,
		},
	}
}

func mapAWSDisk(regionID string, d aws.SDisk) CloudDisk {
	var vmID string
	for _, att := range d.Attachments {
		if strings.TrimSpace(att.InstanceId) != "" {
			vmID = att.InstanceId
			break
		}
	}
	attachStatus := "available"
	if vmID != "" {
		attachStatus = "attached"
	}
	device := d.GetDeviceName()
	isSystem := strings.HasSuffix(device, "a") || strings.HasSuffix(device, "a1") || strings.HasSuffix(device, "1")

	return CloudDisk{
		ExternalID:         d.VolumeId,
		RegionID:           regionID,
		ZoneID:             d.AvailabilityZone,
		Name:               d.GetName(),
		Status:             normalizeDiskStatus(d.GetStatus()),
		DiskType:           d.VolumeType,
		SizeGB:             d.Size,
		IsSystem:           isSystem,
		AttachStatus:       attachStatus,
		VMExternalID:       vmID,
		DeleteWithInstance: d.GetIsAutoDelete(),
		IOPS:               d.Iops,
		ThroughputMbps:     d.Throughput,
		Tags:               awsTagsMap(&d.AwsTags),
		Metadata: map[string]any{
			"device":      device,
			"encrypted":   d.Encrypted,
			"snapshot_id": d.SnapshotId,
			"raw_status":  d.State,
		},
	}
}

func mapAWSEip(regionID string, e aws.SEipAddress) CloudEip {
	bindStatus := "unbound"
	if e.InstanceId != "" || e.AssociationId != "" {
		bindStatus = "bound"
	}
	return CloudEip{
		ExternalID:   e.AllocationId,
		RegionID:     regionID,
		Name:         e.GetName(),
		Status:       normalizeEipStatus(e.GetStatus()),
		IPAddress:    e.PublicIp,
		BillingType:  "postpaid",
		BindStatus:   bindStatus,
		VMExternalID: e.InstanceId,
		Tags:         awsTagsMap(&e.AwsTags),
		Metadata: map[string]any{
			"association_id":       e.AssociationId,
			"network_interface_id": e.NetworkInterfaceId,
			"private_ip":           e.PrivateIpAddress,
			"domain":               e.Domain,
		},
	}
}

func (a *awsRegionAdapter) ListZones(ctx context.Context) ([]CloudZone, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	zones, err := a.region.GetZones("")
	if err != nil {
		return nil, err
	}
	out := make([]CloudZone, 0, len(zones))
	for _, z := range zones {
		status := "unavailable"
		if strings.EqualFold(z.ZoneState, "available") {
			status = "available"
		}
		out = append(out, CloudZone{
			ID:       z.ZoneName,
			Name:     z.ZoneName,
			RegionID: a.regionID,
			Status:   status,
		})
	}
	return out, nil
}

func (a *awsRegionAdapter) ListVpcsWithSubnets(ctx context.Context) ([]CloudVpc, []CloudSubnet, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	vpcs, err := a.region.GetVpcs(nil)
	if err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	subnets, err := a.region.GetNetwroks(nil, "", "")
	if err != nil {
		return nil, nil, err
	}

	outVpcs := make([]CloudVpc, 0, len(vpcs))
	for i := range vpcs {
		v := vpcs[i]
		outVpcs = append(outVpcs, CloudVpc{
			ExternalID: v.VpcId,
			RegionID:   a.regionID,
			Name:       v.GetName(),
			Status:     v.GetStatus(),
			CidrBlock:  v.GetCidrBlock(),
			IsDefault:  v.IsDefault,
			Tags:       awsTagsMap(&v.AwsTags),
		})
	}

	outSubnets := make([]CloudSubnet, 0, len(subnets))
	for i := range subnets {
		s := subnets[i]
		outSubnets = append(outSubnets, CloudSubnet{
			ExternalID:       s.SubnetId,
			RegionID:         a.regionID,
			ZoneID:           s.AvailabilityZone,
			VpcExternalID:    s.VpcId,
			Name:             s.GetName(),
			Status:           strings.ToLower(s.State),
			CidrBlock:        s.CidrBlock,
			AvailableIPCount: s.AvailableIpAddressCount,
			IsDefault:        s.DefaultForAz,
			Tags:             awsTagsMap(&s.AwsTags),
		})
	}
	return outVpcs, outSubnets, nil
}

func (a *awsRegionAdapter) ListEips(ctx context.Context) ([]CloudEip, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	eips, err := a.region.GetEips("", "", "")
	if err != nil {
		return nil, err
	}
	out := make([]CloudEip, 0, len(eips))
	for i := range eips {
		out = append(out, mapAWSEip(a.regionID, eips[i]))
	}
	return out, nil
}

func newAWSSession(spec AccountSpec, regionID string) (*session.Session, error) {
	if strings.TrimSpace(spec.AccessKeyID) == "" || strings.TrimSpace(spec.SecretAccessKey) == "" {
		return nil, fmt.Errorf("aws access_key_id and secret_access_key are required")
	}
	proxyFunc, err := parseProxyFunc(spec.ProxyURL)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = proxyFunc
	httpClient := &http.Client{
		Timeout:   30 * time.Second,
		Transport: transport,
	}

	sess, err := session.NewSession(&awsSDK.Config{
		Region:      awsSDK.String(regionID),
		Credentials: credentials.NewStaticCredentials(spec.AccessKeyID, spec.SecretAccessKey, ""),
		HTTPClient:  httpClient,
	})
	if err != nil {
		return nil, fmt.Errorf("create aws session: %w", err)
	}
	if strings.TrimSpace(spec.AccountID) != "" {
		partition := "aws"
		if strings.TrimSpace(spec.CloudEnv) == AWSEnvChina || strings.HasPrefix(regionID, "cn-") {
			partition = "aws-cn"
		}
		roleName := strings.TrimSpace(spec.AssumeRoleName)
		if roleName == "" {
			roleName = aws.DefaultAssumeRoleName
		}
		roleARN := fmt.Sprintf("arn:%s:iam::%s:role/%s", partition, strings.TrimSpace(spec.AccountID), roleName)
		sess = sess.Copy(&awsSDK.Config{Credentials: stscreds.NewCredentials(sess, roleARN)})
	}
	return sess, nil
}

func newAWSEC2Client(spec AccountSpec, regionID string) (*ec2.EC2, error) {
	sess, err := newAWSSession(spec, regionID)
	if err != nil {
		return nil, err
	}
	return ec2.New(sess), nil
}

func newAWSCloudWatchClient(spec AccountSpec, regionID string) (*cloudwatch.CloudWatch, error) {
	sess, err := newAWSSession(spec, regionID)
	if err != nil {
		return nil, err
	}
	return cloudwatch.New(sess), nil
}

type awsEC2Client interface {
	DescribeInstancesWithContext(ctx awsSDK.Context, input *ec2.DescribeInstancesInput, opts ...request.Option) (*ec2.DescribeInstancesOutput, error)
	DescribeAddressesWithContext(ctx awsSDK.Context, input *ec2.DescribeAddressesInput, opts ...request.Option) (*ec2.DescribeAddressesOutput, error)
	ModifyInstanceAttributeWithContext(ctx awsSDK.Context, input *ec2.ModifyInstanceAttributeInput, opts ...request.Option) (*ec2.ModifyInstanceAttributeOutput, error)
	TerminateInstancesWithContext(ctx awsSDK.Context, input *ec2.TerminateInstancesInput, opts ...request.Option) (*ec2.TerminateInstancesOutput, error)
	DisassociateAddressWithContext(ctx awsSDK.Context, input *ec2.DisassociateAddressInput, opts ...request.Option) (*ec2.DisassociateAddressOutput, error)
	ReleaseAddressWithContext(ctx awsSDK.Context, input *ec2.ReleaseAddressInput, opts ...request.Option) (*ec2.ReleaseAddressOutput, error)
	DescribeVolumesWithContext(ctx awsSDK.Context, input *ec2.DescribeVolumesInput, opts ...request.Option) (*ec2.DescribeVolumesOutput, error)
	DeleteVolumeWithContext(ctx awsSDK.Context, input *ec2.DeleteVolumeInput, opts ...request.Option) (*ec2.DeleteVolumeOutput, error)
}

var _ awsEC2Client = (*ec2.EC2)(nil)

var (
	awsDeleteVolumePollInterval = 2 * time.Second
	awsDeleteVolumePollTimeout  = 90 * time.Second
)

type awsBoundEIP struct {
	allocationID  string
	associationID string
}

func isAWSErrorCode(err error, codes ...string) bool {
	if err == nil {
		return false
	}
	var aerr awserr.Error
	if errors.As(err, &aerr) {
		for _, code := range codes {
			if strings.EqualFold(aerr.Code(), code) {
				return true
			}
		}
	}
	lower := strings.ToLower(err.Error())
	for _, code := range codes {
		if strings.Contains(lower, strings.ToLower(code)) {
			return true
		}
	}
	return false
}

func isAWSInstanceNotFound(err error) bool {
	return isAWSErrorCode(err, "InvalidInstanceID.NotFound")
}

func collectAWSInstanceRetainedDataVolumes(out *ec2.DescribeInstancesOutput, vmExternalID string) []string {
	if out == nil {
		return nil
	}
	var volIDs []string
	for _, res := range out.Reservations {
		if res == nil {
			continue
		}
		for _, inst := range res.Instances {
			if inst == nil {
				continue
			}
			if id := strings.TrimSpace(awsSDK.StringValue(inst.InstanceId)); id != "" && id != vmExternalID {
				continue
			}
			rootDev := strings.TrimSpace(awsSDK.StringValue(inst.RootDeviceName))
			for _, bdm := range inst.BlockDeviceMappings {
				if bdm == nil || bdm.Ebs == nil {
					continue
				}
				volID := strings.TrimSpace(awsSDK.StringValue(bdm.Ebs.VolumeId))
				if volID == "" {
					continue
				}
				devName := strings.TrimSpace(awsSDK.StringValue(bdm.DeviceName))
				if rootDev != "" && strings.EqualFold(devName, rootDev) {
					continue
				}
				if awsSDK.BoolValue(bdm.Ebs.DeleteOnTermination) {
					continue
				}
				volIDs = appendUniqueString(volIDs, volID)
			}
		}
	}
	return volIDs
}

func collectAWSBoundEIPs(out *ec2.DescribeAddressesOutput) []awsBoundEIP {
	if out == nil {
		return nil
	}
	seen := make(map[string]struct{}, len(out.Addresses))
	eips := make([]awsBoundEIP, 0, len(out.Addresses))
	for _, addr := range out.Addresses {
		if addr == nil {
			continue
		}
		allocID := strings.TrimSpace(awsSDK.StringValue(addr.AllocationId))
		if allocID == "" {
			continue
		}
		if _, dup := seen[allocID]; dup {
			continue
		}
		seen[allocID] = struct{}{}
		eips = append(eips, awsBoundEIP{
			allocationID:  allocID,
			associationID: strings.TrimSpace(awsSDK.StringValue(addr.AssociationId)),
		})
	}
	return eips
}

func waitForAWSVolumeAvailable(ctx context.Context, ec2Cli awsEC2Client, volumeID string) (bool, error) {
	interval := awsDeleteVolumePollInterval
	if interval <= 0 {
		interval = time.Second
	}
	timeout := awsDeleteVolumePollTimeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	maxInterval := interval * 4
	if maxInterval > 5*time.Second && interval <= 5*time.Second {
		maxInterval = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)

	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		out, err := ec2Cli.DescribeVolumesWithContext(ctx, &ec2.DescribeVolumesInput{
			VolumeIds: []*string{awsSDK.String(volumeID)},
		})
		if err != nil {
			if isAWSErrorCode(err, "InvalidVolume.NotFound") {
				return false, nil
			}
			return false, fmt.Errorf("describe volume %s: %w", volumeID, err)
		}
		if out == nil || len(out.Volumes) == 0 || out.Volumes[0] == nil {
			return false, nil
		}
		state := strings.ToLower(strings.TrimSpace(awsSDK.StringValue(out.Volumes[0].State)))
		switch state {
		case "available":
			return true, nil
		case "deleted", "deleting":
			return false, nil
		}
		if time.Now().After(deadline) {
			return false, fmt.Errorf("timed out waiting for volume %s to become available (last state: %s)", volumeID, state)
		}
		if err := waitUntilCanceledOrInterval(ctx, interval); err != nil {
			return false, err
		}
		if interval < maxInterval {
			interval = interval * 3 / 2
			if interval > maxInterval {
				interval = maxInterval
			}
		}
	}
}

func deleteAWSVM(ctx context.Context, ec2Cli awsEC2Client, vmExternalID string, opts DeleteVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	var dataVolumeIDs []string
	if opts.DeleteDataDisks {
		descOut, err := ec2Cli.DescribeInstancesWithContext(ctx, &ec2.DescribeInstancesInput{
			InstanceIds: []*string{awsSDK.String(vmExternalID)},
		})
		if err != nil {
			if isAWSInstanceNotFound(err) {
				return nil
			}
			return fmt.Errorf("aws describe instance %s before delete: %w", vmExternalID, err)
		}
		dataVolumeIDs = collectAWSInstanceRetainedDataVolumes(descOut, vmExternalID)
	}

	var boundEIPs []awsBoundEIP
	if opts.DeletePublicIP {
		addrOut, err := ec2Cli.DescribeAddressesWithContext(ctx, &ec2.DescribeAddressesInput{
			Filters: []*ec2.Filter{{
				Name:   awsSDK.String("instance-id"),
				Values: []*string{awsSDK.String(vmExternalID)},
			}},
		})
		if err != nil && !isAWSInstanceNotFound(err) {
			return fmt.Errorf("aws describe addresses for %s before delete: %w", vmExternalID, err)
		}
		boundEIPs = collectAWSBoundEIPs(addrOut)
	}

	_, err := ec2Cli.ModifyInstanceAttributeWithContext(ctx, &ec2.ModifyInstanceAttributeInput{
		InstanceId: awsSDK.String(vmExternalID),
		DisableApiTermination: &ec2.AttributeBooleanValue{
			Value: awsSDK.Bool(false),
		},
	})
	if err != nil {
		if !isAWSInstanceNotFound(err) {
			return fmt.Errorf("aws disable termination protection for %s: %w", vmExternalID, err)
		}
		if len(boundEIPs) == 0 && len(dataVolumeIDs) == 0 {
			return nil
		}
	} else {
		_, err = ec2Cli.TerminateInstancesWithContext(ctx, &ec2.TerminateInstancesInput{
			InstanceIds: []*string{awsSDK.String(vmExternalID)},
		})
		if err != nil && !isAWSInstanceNotFound(err) {
			return err
		}
	}

	var cleanupErrs []error
	if opts.DeletePublicIP {
		for _, eip := range boundEIPs {
			if err := ctx.Err(); err != nil {
				cleanupErrs = append(cleanupErrs, err)
				break
			}
			if eip.associationID != "" {
				if _, err := ec2Cli.DisassociateAddressWithContext(ctx, &ec2.DisassociateAddressInput{
					AssociationId: awsSDK.String(eip.associationID),
				}); err != nil && !isAWSErrorCode(err, "InvalidAssociationID.NotFound") {
					cleanupErrs = append(cleanupErrs, fmt.Errorf("disassociate eip %s (%s): %w", eip.allocationID, eip.associationID, err))
					continue
				}
			}
			if _, err := ec2Cli.ReleaseAddressWithContext(ctx, &ec2.ReleaseAddressInput{
				AllocationId: awsSDK.String(eip.allocationID),
			}); err != nil && !isAWSErrorCode(err, "InvalidAllocationID.NotFound") {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("release eip %s: %w", eip.allocationID, err))
			}
		}
	}

	if opts.DeleteDataDisks {
		for _, volID := range dataVolumeIDs {
			if err := ctx.Err(); err != nil {
				cleanupErrs = append(cleanupErrs, err)
				break
			}
			ready, err := waitForAWSVolumeAvailable(ctx, ec2Cli, volID)
			if err != nil {
				cleanupErrs = append(cleanupErrs, err)
				continue
			}
			if !ready {
				continue
			}
			if _, err := ec2Cli.DeleteVolumeWithContext(ctx, &ec2.DeleteVolumeInput{
				VolumeId: awsSDK.String(volID),
			}); err != nil && !isAWSErrorCode(err, "InvalidVolume.NotFound") {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("delete volume %s: %w", volID, err))
			}
		}
	}

	if len(cleanupErrs) > 0 {
		return fmt.Errorf("aws vm %s terminated, cleanup failed: %w", vmExternalID, errors.Join(cleanupErrs...))
	}
	return nil
}

func rebootAWSVM(ctx context.Context, ec2Cli *ec2.EC2, vmExternalID string) error {
	_, err := ec2Cli.RebootInstancesWithContext(ctx, &ec2.RebootInstancesInput{
		InstanceIds: []*string{awsSDK.String(vmExternalID)},
	})
	return err
}

func nextFreeAWSDeviceName(mappings []aws.InstanceBlockDeviceMapping) (string, error) {
	usedLetters := make(map[byte]bool, len(mappings))
	for _, bdm := range mappings {
		if bdm.DeviceName == nil {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(*bdm.DeviceName))
		var suffix string
		switch {
		case strings.HasPrefix(name, "/dev/xvd"):
			suffix = strings.TrimPrefix(name, "/dev/xvd")
		case strings.HasPrefix(name, "/dev/sd"):
			suffix = strings.TrimPrefix(name, "/dev/sd")
		}
		if len(suffix) >= 1 && suffix[0] >= 'a' && suffix[0] <= 'z' {
			usedLetters[suffix[0]] = true
		}
	}
	for ch := byte('f'); ch <= byte('p'); ch++ {
		if !usedLetters[ch] {
			return "/dev/sd" + string(ch), nil
		}
	}
	return "", errors.New("aws attach disk: no free block device name available in /dev/sdf-/dev/sdp")
}

func normalizeAWSCloudWatchPeriod(intervalSeconds int) int64 {
	if intervalSeconds <= 60 {
		return 60
	}
	return int64(((intervalSeconds + 59) / 60) * 60)
}

type awsCWMetricSpec struct {
	metricName     string
	fallbackMetric string
	stat           string
	unit           string
	divideByPeriod bool
}

func awsCloudWatchSpecForCanonical(name string) (awsCWMetricSpec, bool) {
	switch name {
	case MetricCPUUsage:
		return awsCWMetricSpec{metricName: "CPUUtilization", stat: "Average", unit: "%", divideByPeriod: false}, true
	case MetricNetRxBps:
		return awsCWMetricSpec{metricName: "NetworkIn", stat: "Sum", unit: "B/s", divideByPeriod: true}, true
	case MetricNetTxBps:
		return awsCWMetricSpec{metricName: "NetworkOut", stat: "Sum", unit: "B/s", divideByPeriod: true}, true
	case MetricDiskReadBps:
		return awsCWMetricSpec{metricName: "DiskReadBytes", fallbackMetric: "EBSReadBytes", stat: "Sum", unit: "B/s", divideByPeriod: true}, true
	case MetricDiskWriteBps:
		return awsCWMetricSpec{metricName: "DiskWriteBytes", fallbackMetric: "EBSWriteBytes", stat: "Sum", unit: "B/s", divideByPeriod: true}, true
	case MetricDiskReadIOPS:
		return awsCWMetricSpec{metricName: "DiskReadOps", fallbackMetric: "EBSReadOps", stat: "Sum", unit: "ops/s", divideByPeriod: true}, true
	case MetricDiskWriteIOPS:
		return awsCWMetricSpec{metricName: "DiskWriteOps", fallbackMetric: "EBSWriteOps", stat: "Sum", unit: "ops/s", divideByPeriod: true}, true
	default:
		return awsCWMetricSpec{}, false
	}
}

func fetchAWSCloudWatchMetrics(ctx context.Context, cwCli *cloudwatch.CloudWatch, req MetricQuery) ([]MetricSeries, error) {
	if strings.TrimSpace(req.VMExternalID) == "" {
		return nil, errors.New("aws get metrics requires vm_external_id")
	}
	period := normalizeAWSCloudWatchPeriod(req.IntervalSeconds)
	names := req.MetricNames
	if len(names) == 0 {
		names = CoreMetricNames()
	}

	dims := []*cloudwatch.Dimension{{
		Name:  awsSDK.String("InstanceId"),
		Value: awsSDK.String(req.VMExternalID),
	}}

	queryOne := func(cwName, stat string) ([]*cloudwatch.Datapoint, error) {
		out, err := cwCli.GetMetricStatisticsWithContext(ctx, &cloudwatch.GetMetricStatisticsInput{
			Namespace:  awsSDK.String("AWS/EC2"),
			MetricName: awsSDK.String(cwName),
			Dimensions: dims,
			StartTime:  awsSDK.Time(req.StartTime),
			EndTime:    awsSDK.Time(req.EndTime),
			Period:     awsSDK.Int64(period),
			Statistics: []*string{awsSDK.String(stat)},
		})
		if err != nil {
			return nil, fmt.Errorf("aws cloudwatch %s: %w", cwName, err)
		}
		return out.Datapoints, nil
	}

	series := make([]MetricSeries, 0, len(names))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		spec, ok := awsCloudWatchSpecForCanonical(name)
		if !ok {
			if name != MetricMemUsage && name != MetricDiskUsage {
				series = append(series, MetricSeries{
					Name:   name,
					Unit:   defaultUnitForMetric(name),
					Points: []MetricPoint{},
				})
			}
			continue
		}

		dps, err := queryOne(spec.metricName, spec.stat)
		if err != nil {
			return nil, err
		}
		if len(dps) == 0 && spec.fallbackMetric != "" {
			dps, err = queryOne(spec.fallbackMetric, spec.stat)
			if err != nil {
				return nil, err
			}
		}

		points := make([]MetricPoint, 0, len(dps))
		for _, dp := range dps {
			if dp == nil || dp.Timestamp == nil {
				continue
			}
			var val float64
			if spec.stat == "Average" {
				if dp.Average == nil {
					continue
				}
				val = *dp.Average
			} else {
				if dp.Sum == nil {
					continue
				}
				val = *dp.Sum
				if spec.divideByPeriod {
					val = val / float64(period)
				}
			}
			points = append(points, MetricPoint{
				Timestamp: *dp.Timestamp,
				Value:     val,
			})
		}
		sort.Slice(points, func(i, j int) bool {
			return points[i].Timestamp.Before(points[j].Timestamp)
		})
		series = append(series, MetricSeries{
			Name:   name,
			Unit:   spec.unit,
			Points: points,
		})
	}
	return series, nil
}

func mapEC2IpPermissions(direction string, perms []*ec2.IpPermission) []SecurityGroupRule {
	var rules []SecurityGroupRule
	for _, perm := range perms {
		if perm == nil {
			continue
		}
		proto := strings.ToLower(strings.TrimSpace(awsSDK.StringValue(perm.IpProtocol)))
		if proto == "" || proto == "-1" {
			proto = "any"
		}
		ports := ""
		if perm.FromPort != nil && perm.ToPort != nil {
			from := awsSDK.Int64Value(perm.FromPort)
			to := awsSDK.Int64Value(perm.ToPort)
			if from > 0 && to > 0 {
				if from == to {
					ports = strconv.FormatInt(from, 10)
				} else {
					ports = fmt.Sprintf("%d-%d", from, to)
				}
			}
		}

		addRule := func(cidr, desc string) {
			if strings.TrimSpace(cidr) == "" {
				return
			}
			rules = append(rules, SecurityGroupRule{
				Direction:   direction,
				Action:      "allow",
				Protocol:    proto,
				Ports:       ports,
				CIDR:        cidr,
				Description: desc,
			})
		}

		for _, r := range perm.IpRanges {
			if r != nil {
				addRule(awsSDK.StringValue(r.CidrIp), awsSDK.StringValue(r.Description))
			}
		}
		for _, r := range perm.Ipv6Ranges {
			if r != nil {
				addRule(awsSDK.StringValue(r.CidrIpv6), awsSDK.StringValue(r.Description))
			}
		}
		for _, r := range perm.PrefixListIds {
			if r != nil {
				addRule(awsSDK.StringValue(r.PrefixListId), awsSDK.StringValue(r.Description))
			}
		}
		for _, r := range perm.UserIdGroupPairs {
			if r != nil {
				addRule(awsSDK.StringValue(r.GroupId), awsSDK.StringValue(r.Description))
			}
		}
	}
	return rules
}

func mapAWSEc2SecurityGroup(regionID string, sg *ec2.SecurityGroup) CloudSecGroup {
	groupID := awsSDK.StringValue(sg.GroupId)
	var tags map[string]string
	var tagName string
	if len(sg.Tags) > 0 {
		tags = make(map[string]string, len(sg.Tags))
		for _, t := range sg.Tags {
			if t == nil {
				continue
			}
			k := awsSDK.StringValue(t.Key)
			v := awsSDK.StringValue(t.Value)
			if k != "" {
				tags[k] = v
			}
			if k == "Name" && v != "" {
				tagName = v
			}
		}
	}
	name := tagName
	if name == "" {
		name = awsSDK.StringValue(sg.GroupName)
	}
	if name == "" {
		name = groupID
	}

	ingress := mapEC2IpPermissions("ingress", sg.IpPermissions)
	egress := mapEC2IpPermissions("egress", sg.IpPermissionsEgress)
	rules := make([]SecurityGroupRule, 0, len(ingress)+len(egress))
	rules = append(rules, ingress...)
	rules = append(rules, egress...)

	return CloudSecGroup{
		ExternalID:    groupID,
		RegionID:      regionID,
		VpcExternalID: awsSDK.StringValue(sg.VpcId),
		Name:          name,
		Status:        "available",
		Description:   awsSDK.StringValue(sg.Description),
		Rules:         rules,
		Tags:          tags,
	}
}

func (a *awsRegionAdapter) ListSecurityGroups(ctx context.Context) ([]CloudSecGroup, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ec2Cli, err := newAWSEC2Client(a.spec, a.regionID)
	if err != nil {
		return nil, err
	}

	// DescribeSecurityGroups returns IpPermissions and IpPermissionsEgress inline
	// in a single paginated region call (zero per-SG GetSecurityGroupRules N+1 calls).
	var out []CloudSecGroup
	err = ec2Cli.DescribeSecurityGroupsPagesWithContext(ctx, &ec2.DescribeSecurityGroupsInput{},
		func(page *ec2.DescribeSecurityGroupsOutput, lastPage bool) bool {
			for _, sg := range page.SecurityGroups {
				if sg == nil {
					continue
				}
				out = append(out, mapAWSEc2SecurityGroup(a.regionID, sg))
			}
			return !lastPage
		},
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (a *awsRegionAdapter) ListDisks(ctx context.Context) ([]CloudDisk, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	disks, err := a.region.GetDisks("", "", "", nil)
	if err != nil {
		return nil, err
	}
	out := make([]CloudDisk, 0, len(disks))
	for i := range disks {
		out = append(out, mapAWSDisk(a.regionID, disks[i]))
	}
	return out, nil
}

func (a *awsRegionAdapter) ListVMs(ctx context.Context) ([]CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	instances, err := a.region.GetInstances("", "", nil)
	if err != nil {
		return nil, err
	}
	out := make([]CloudVM, 0, len(instances))
	for i := range instances {
		out = append(out, mapAWSInstance(a.regionID, instances[i]))
	}
	return out, nil
}

func (a *awsRegionAdapter) ListSnapshots(ctx context.Context) ([]CloudSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	snaps, err := a.region.GetSnapshots("", "", nil)
	if err != nil {
		return nil, err
	}
	out := make([]CloudSnapshot, 0, len(snaps))
	for i := range snaps {
		s := snaps[i]
		var createdAt *time.Time
		if !s.StartTime.IsZero() {
			t := s.StartTime
			createdAt = &t
		}
		out = append(out, CloudSnapshot{
			ExternalID:     s.SnapshotId,
			RegionID:       a.regionID,
			Name:           s.GetName(),
			Status:         normalizeSnapshotStatus(s.State),
			DiskExternalID: s.VolumeId,
			SizeGB:         int(s.VolumeSize),
			CreatedAtCloud: createdAt,
			Tags:           awsTagsMap(&s.AwsTags),
		})
	}
	return out, nil
}

func (a *awsRegionAdapter) ListOwnImages(ctx context.Context) ([]CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	imgs, err := a.region.GetImages(aws.ImageStatusAvailable, aws.ImageOwnerSelf, nil, "", "", nil, "", false)
	if err != nil {
		return nil, err
	}
	out := make([]CloudImage, 0, len(imgs))
	for i := range imgs {
		out = append(out, mapAWSImage(a.regionID, imgs[i], "self", ""))
	}
	return out, nil
}

func mapAWSImage(regionID string, img aws.SImage, ownerType, catalogKey string) CloudImage {
	return CloudImage{
		ExternalID:     img.ImageId,
		RegionID:       regionID,
		Name:           img.GetName(),
		Status:         "available",
		OSType:         strings.ToLower(string(img.GetOsType())),
		OSDistribution: img.GetOsDist(),
		OSVersion:      img.GetOsVersion(),
		OSArch:         img.GetOsArch(),
		SizeGB:         img.GetMinOsDiskSizeGb(),
		OwnerType:      ownerType,
		CatalogKey:     catalogKey,
		Tags:           awsTagsMap(&img.AwsTags),
	}
}

func (a *awsRegionAdapter) ListSkus(ctx context.Context, zoneID string) ([]CloudSku, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if types, err := a.region.GetInstanceTypes(""); err == nil && len(types) > 0 {
		seen := make(map[string]struct{}, len(types))
		out := make([]CloudSku, 0, len(types))
		for _, t := range types {
			name := strings.TrimSpace(t.Product.Attributes.InstanceType)
			if name == "" {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			arch := strings.ToLower(strings.TrimSpace(t.Product.Attributes.ProcessorArchitecture))
			if arch == "64-bit" || arch == "" {
				arch = "x86_64"
			}
			out = append(out, CloudSku{
				Name:               name,
				InstanceTypeFamily: t.Product.Attributes.InstanceFamily,
				RegionID:           a.regionID,
				ZoneID:             zoneID,
				VCPU:               t.Product.Attributes.Vcpu,
				MemoryMB:           parseAWSMemoryMB(t.Product.Attributes.Memory),
				CPUArch:            arch,
				Status:             "available",
			})
		}
		if len(out) > 0 {
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			return out, nil
		}
	} else if err != nil && IsThrottleError(err) {
		return nil, err
	}

	// Fallback to EC2 DescribeInstanceTypes (supports all regions including ChinaCloud).
	var all []CloudSku
	seen := make(map[string]struct{})
	nextToken := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		items, next, err := a.region.DescribeInstanceTypes("", nextToken)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item.InstanceType == "" {
				continue
			}
			if _, dup := seen[item.InstanceType]; dup {
				continue
			}
			seen[item.InstanceType] = struct{}{}
			family := ""
			if dot := strings.Index(item.InstanceType, "."); dot > 0 {
				family = item.InstanceType[:dot]
			}
			all = append(all, CloudSku{
				Name:               item.InstanceType,
				InstanceTypeFamily: family,
				RegionID:           a.regionID,
				ZoneID:             zoneID,
				Status:             "available",
			})
		}
		if next == "" || len(items) == 0 {
			break
		}
		nextToken = next
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Name < all[j].Name })
	return all, nil
}

func (a *awsRegionAdapter) GetRegionPricing(ctx context.Context, skuName string) (RegionPricing, error) {
	if err := ctx.Err(); err != nil {
		return RegionPricing{}, err
	}
	if strings.EqualFold(strings.TrimSpace(a.spec.CloudEnv), AWSEnvChina) ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.regionID)), "cn-") {
		return RegionPricing{
			Provider:  ProviderAWS,
			RegionID:  a.regionID,
			Currency:  "USD",
			Source:    "aws_pricing",
			FetchedAt: time.Now().UTC(),
			Partial:   true,
			Compute:   make(map[string]ComputeSkuPrice),
			Disks:     make(map[string]DiskTypePricing),
		}, nil
	}
	var (
		pricingCli pricingiface.PricingAPI
		err        error
	)
	if a.pricingClientFn != nil {
		pricingCli, err = a.pricingClientFn()
	} else {
		pricingCli, err = newAWSPricingClient(a.spec)
	}
	if err != nil {
		if isAWSPricingPermissionError(err) {
			return RegionPricing{
				Provider:          ProviderAWS,
				RegionID:          a.regionID,
				Currency:          "USD",
				Source:            "aws_pricing",
				FetchedAt:         time.Now().UTC(),
				Partial:           true,
				Compute:           make(map[string]ComputeSkuPrice),
				Disks:             make(map[string]DiskTypePricing),
				PublicIPHourlyUSD: float64Ptr(defaultAWSPublicIPHourly),
			}, nil
		}
		return RegionPricing{}, err
	}
	return FetchAWSRegionPricing(ctx, pricingCli, a.regionID, skuName)
}

func parseAWSMemoryMB(raw string) int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	s = strings.ReplaceAll(s, ",", "")
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0
	}
	val, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	unit := ""
	if len(fields) > 1 {
		unit = strings.ToLower(fields[1])
	}
	switch unit {
	case "mib", "mb":
		return int(val)
	default: // GiB / GB
		return int(val * 1024)
	}
}

func (a *awsRegionAdapter) ListCuratedPublicImages(ctx context.Context) ([]CloudImage, error) {
	templates := CuratedCatalogForProvider(ProviderAWS)
	cloudEnv := a.region.GetCloudEnv()
	out := make([]CloudImage, 0, len(templates))

	for _, tpl := range templates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if tpl.AWS == nil {
			continue
		}
		ownerID := tpl.AWS.OwnerID
		if cloudEnv == AWSEnvChina && tpl.AWS.ChinaOwnerID != "" {
			ownerID = tpl.AWS.ChinaOwnerID
		}
		imgs, err := a.region.GetImages(aws.ImageStatusAvailable, nil, nil, tpl.AWS.NamePattern, "hvm", []string{ownerID}, "", false)
		if err != nil {
			if IsThrottleError(err) {
				return nil, err
			}
			continue
		}
		if len(imgs) == 0 {
			continue
		}
		sort.Slice(imgs, func(i, j int) bool {
			return imgs[i].CreationTime.After(imgs[j].CreationTime)
		})
		newest := imgs[0]
		ci := mapAWSImage(a.regionID, newest, "public", tpl.Key)
		ci.OSType = tpl.OSType
		ci.OSDistribution = tpl.OSDistribution
		ci.OSVersion = tpl.OSVersion
		if ci.OSArch == "" {
			ci.OSArch = tpl.OSArch
		}
		out = append(out, ci)
	}
	return out, nil
}

func waitForAWSVMReady(ctx context.Context, fetchState func(context.Context) (string, error), pollInterval time.Duration) error {
	if pollInterval <= 0 {
		pollInterval = time.Second
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		state, err := fetchState(ctx)
		if err != nil {
			return err
		}
		if normalizeVMStatus(state) != "pending" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for instance state to leave %q", state)
		}
		if err := waitUntilCanceledOrInterval(ctx, pollInterval); err != nil {
			return err
		}
	}
}

func normalizeAWSSystemDisk(spec DiskSpec, osType string, imgMinGB int) (DiskSpec, error) {
	spec.DiskType = strings.TrimSpace(spec.DiskType)
	if spec.DiskType == "" {
		spec.DiskType = "gp3"
	}
	if strings.EqualFold(spec.DiskType, "st1") || strings.EqualFold(spec.DiskType, "sc1") {
		return DiskSpec{}, fmt.Errorf("aws system disk type %q is not bootable; use gp3, gp2, or io2", spec.DiskType)
	}
	if spec.SizeGB <= 0 {
		if strings.EqualFold(strings.TrimSpace(osType), "windows") {
			spec.SizeGB = 30
		} else {
			spec.SizeGB = 20
		}
	}
	if imgMinGB > spec.SizeGB {
		spec.SizeGB = imgMinGB
	}
	return spec, nil
}

func (a *awsRegionAdapter) CreateVM(ctx context.Context, opts CreateVMOptions) (CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return CloudVM{}, err
	}
	if _, err := normalizeAWSSystemDisk(opts.SystemDisk, opts.OSType, 0); err != nil {
		return CloudVM{}, err
	}
	img, err := a.region.GetImage(opts.ImageID)
	if err != nil {
		return CloudVM{}, fmt.Errorf("aws get image %q: %w", opts.ImageID, err)
	}
	zoneID := strings.TrimSpace(opts.ZoneID)
	if zoneID == "" && opts.SubnetExternalID != "" {
		subnets, err := a.region.GetNetwroks([]string{opts.SubnetExternalID}, "", "")
		if err == nil && len(subnets) > 0 {
			zoneID = subnets[0].AvailabilityZone
		}
	}
	if zoneID == "" {
		return CloudVM{}, fmt.Errorf("zone_id is required for AWS CreateVM")
	}

	osType := strings.TrimSpace(opts.OSType)
	if osType == "" {
		osType = strings.ToLower(string(img.GetOsType()))
	}
	sysDisk, err := normalizeAWSSystemDisk(opts.SystemDisk, osType, img.GetMinOsDiskSizeGb())
	if err != nil {
		return CloudVM{}, err
	}
	disks := []cloudprovider.SDiskInfo{{
		StorageType: sysDisk.DiskType,
		SizeGB:      sysDisk.SizeGB,
		Iops:        sysDisk.IOPS,
		Throughput:  sysDisk.ThroughputMbps,
		Name:        sysDisk.Name,
	}}
	for _, dd := range opts.DataDisks {
		dt := dd.DiskType
		if dt == "" {
			dt = "gp3"
		}
		disks = append(disks, cloudprovider.SDiskInfo{
			StorageType: dt,
			SizeGB:      dd.SizeGB,
			Iops:        dd.IOPS,
			Throughput:  dd.ThroughputMbps,
			Name:        dd.Name,
		})
	}

	keypair := strings.TrimSpace(opts.KeypairName)
	injectKeyViaCloudInit := ""
	if keypair == "" && strings.TrimSpace(opts.PublicKey) != "" {
		kp, err := a.region.SyncKeypair(opts.PublicKey)
		if err == nil {
			keypair = kp
		} else {
			injectKeyViaCloudInit = opts.PublicKey
		}
	}

	userData, err := buildCloudInitUserData(osType, opts.Account, opts.Password, injectKeyViaCloudInit, opts.UserData)
	if err != nil {
		return CloudVM{}, fmt.Errorf("build aws user data: %w", err)
	}

	inst, err := a.region.CreateInstance(
		opts.Name,
		img,
		opts.InstanceType,
		opts.SubnetExternalID,
		opts.SecurityGroupIDs,
		zoneID,
		opts.Description,
		disks,
		"",
		keypair,
		userData,
		opts.Tags,
		false,
		"",
	)
	if err != nil {
		return CloudVM{}, err
	}

	if opts.AllocatePublicIP {
		err := waitForAWSVMReady(ctx, func(c context.Context) (string, error) {
			cur, getErr := a.region.GetInstance(inst.InstanceId)
			if getErr != nil {
				return "", getErr
			}
			return cur.State.Name, nil
		}, time.Second)
		if err != nil {
			return CloudVM{}, wrapPostCreateEIPFailure(inst.InstanceId, "wait vm ready for public ip", err, nil)
		}
		eip, err := a.region.AllocateEIP(&cloudprovider.SEip{Name: opts.Name + "-eip", Tags: opts.Tags})
		if err != nil {
			return CloudVM{}, wrapPostCreateEIPFailure(inst.InstanceId, "allocate aws eip", err, nil)
		}
		if err := a.region.AssociateEip(eip.AllocationId, inst.InstanceId); err != nil {
			return CloudVM{}, wrapPostCreateEIPFailure(inst.InstanceId, "associate aws eip "+eip.AllocationId, err, func() error {
				return a.region.DeallocateEIP(eip.AllocationId)
			})
		}
		if refreshed, err := a.region.GetInstance(inst.InstanceId); err == nil {
			inst = refreshed
		}
	}

	return mapAWSInstance(a.regionID, *inst), nil
}

func (a *awsRegionAdapter) GetVM(ctx context.Context, vmExternalID string) (CloudVM, error) {
	if err := ctx.Err(); err != nil {
		return CloudVM{}, err
	}
	inst, err := a.region.GetInstance(vmExternalID)
	if err != nil {
		return CloudVM{}, err
	}
	return mapAWSInstance(a.regionID, *inst), nil
}

func (a *awsRegionAdapter) StartVM(ctx context.Context, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.StartVM(vmExternalID)
}

func (a *awsRegionAdapter) StopVM(ctx context.Context, vmExternalID string, opts StopVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.StopVM(vmExternalID, opts.Force)
}

func (a *awsRegionAdapter) RebootVM(ctx context.Context, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ec2Cli, err := newAWSEC2Client(a.spec, a.regionID)
	if err != nil {
		return err
	}
	return rebootAWSVM(ctx, ec2Cli, vmExternalID)
}

func (a *awsRegionAdapter) ChangeConfig(ctx context.Context, vmExternalID string, opts ChangeVMConfigOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	instType := strings.TrimSpace(opts.InstanceType)
	if instType == "" {
		return errors.New("aws change_config requires instance_type")
	}
	return a.region.ChangeVMConfig2(vmExternalID, instType)
}

func (a *awsRegionAdapter) RebuildRoot(ctx context.Context, vmExternalID string, opts RebuildRootOptions) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return "", err
	}
	if _, err := ivm.RebuildRoot(ctx, &cloudprovider.SManagedVMRebuildRootConfig{
		Account:     opts.Account,
		Password:    opts.Password,
		ImageId:     opts.ImageID,
		KeypairName: opts.KeypairName,
		PublicKey:   opts.PublicKey,
		SysSizeGB:   opts.SysSizeGB,
		OsType:      opts.OSType,
		UserData:    opts.UserData,
	}); err != nil {
		return "", err
	}
	return vmExternalID, nil
}

func (a *awsRegionAdapter) DeployVM(ctx context.Context, vmExternalID string, opts DeployVMOptions) error {
	if ok, _ := CheckCapability(ProviderAWS, "deploy_vm"); !ok {
		return NewCapabilityNotSupportedError(ProviderAWS, "deploy_vm")
	}
	return NewCapabilityNotSupportedError(ProviderAWS, "deploy_vm")
}

func (a *awsRegionAdapter) UpdateVMName(ctx context.Context, vmExternalID string, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.UpdateVM(vmExternalID, cloudprovider.SInstanceUpdateOptions{NAME: name})
}

func (a *awsRegionAdapter) SetVMTags(ctx context.Context, vmExternalID string, tags map[string]string, replace bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.SetTags(tags, replace)
}

func (a *awsRegionAdapter) SaveImage(ctx context.Context, vmExternalID string, opts SaveImageOptions) (CloudImage, error) {
	if err := ctx.Err(); err != nil {
		return CloudImage{}, err
	}
	img, err := a.region.SaveImage(vmExternalID, &cloudprovider.SaveImageOptions{
		Name:  opts.Name,
		Notes: opts.Notes,
	})
	if err != nil {
		return CloudImage{}, err
	}
	return mapAWSImage(a.regionID, *img, "self", ""), nil
}

func (a *awsRegionAdapter) DeleteVM(ctx context.Context, vmExternalID string, opts DeleteVMOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ec2Cli, err := newAWSEC2Client(a.spec, a.regionID)
	if err != nil {
		return err
	}
	return deleteAWSVM(ctx, ec2Cli, vmExternalID, opts)
}

func (a *awsRegionAdapter) CreateDisk(ctx context.Context, opts CreateDiskOptions) (CloudDisk, error) {
	if err := ctx.Err(); err != nil {
		return CloudDisk{}, err
	}
	diskType := opts.DiskType
	if diskType == "" {
		diskType = "gp3"
	}
	d, err := a.region.CreateDisk(opts.ZoneID, diskType, &cloudprovider.DiskCreateConfig{
		Name:       opts.Name,
		SizeGb:     opts.SizeGB,
		Desc:       opts.Description,
		Iops:       opts.IOPS,
		Throughput: opts.ThroughputMbps,
		SnapshotId: opts.SnapshotID,
		ImageId:    opts.ImageID,
		Tags:       opts.Tags,
	})
	if err != nil {
		return CloudDisk{}, err
	}
	return mapAWSDisk(a.regionID, *d), nil
}

func (a *awsRegionAdapter) AttachDisk(ctx context.Context, diskExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	inst, err := a.region.GetInstance(vmExternalID)
	if err != nil {
		return err
	}
	nextDevice, err := nextFreeAWSDeviceName(inst.BlockDeviceMappings)
	if err != nil {
		return err
	}
	return a.region.AttachDisk(vmExternalID, diskExternalID, nextDevice)
}

func (a *awsRegionAdapter) DetachDisk(ctx context.Context, diskExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DetachDisk(vmExternalID, diskExternalID)
}

func (a *awsRegionAdapter) ResizeDisk(ctx context.Context, diskExternalID string, newSizeGB int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.ResizeDisk(diskExternalID, int64(newSizeGB))
}

func (a *awsRegionAdapter) DeleteDisk(ctx context.Context, diskExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeleteDisk(diskExternalID)
}

func (a *awsRegionAdapter) AllocateEIP(ctx context.Context, opts AllocateEIPOptions) (CloudEip, error) {
	if err := ctx.Err(); err != nil {
		return CloudEip{}, err
	}
	eip, err := a.region.AllocateEIP(&cloudprovider.SEip{
		Name:          opts.Name,
		BandwidthMbps: opts.BandwidthMbps,
		ChargeType:    opts.ChargeType,
		ProjectId:     opts.ProjectID,
		Tags:          opts.Tags,
	})
	if err != nil {
		return CloudEip{}, err
	}
	return mapAWSEip(a.regionID, *eip), nil
}

func (a *awsRegionAdapter) AssociateEIP(ctx context.Context, eipExternalID, vmExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.AssociateEip(eipExternalID, vmExternalID)
}

func (a *awsRegionAdapter) DissociateEIP(ctx context.Context, eipExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	eip, err := a.region.GetEip(eipExternalID)
	if err != nil {
		return err
	}
	if eip.AssociationId == "" {
		return nil
	}
	return eip.Dissociate()
}

func (a *awsRegionAdapter) ReleaseEIP(ctx context.Context, eipExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeallocateEIP(eipExternalID)
}

func (a *awsRegionAdapter) SetVMSecurityGroups(ctx context.Context, vmExternalID string, secGroupExternalIDs []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ivm, err := a.region.GetIVMById(vmExternalID)
	if err != nil {
		return err
	}
	return ivm.SetSecurityGroups(secGroupExternalIDs)
}

func (a *awsRegionAdapter) SyncSecurityGroupRules(ctx context.Context, secGroupExternalID string, rules []SecurityGroupRule) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sg, err := a.region.GetISecurityGroupById(secGroupExternalID)
	if err != nil {
		return err
	}
	return syncCloudmuxSecurityGroupRules(ctx, sg, rules, true)
}

func (a *awsRegionAdapter) CreateSnapshot(ctx context.Context, opts CreateSnapshotOptions) (CloudSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return CloudSnapshot{}, err
	}
	s, err := a.region.CreateSnapshot(opts.DiskExternalID, opts.Name, opts.Description)
	if err != nil {
		return CloudSnapshot{}, err
	}
	var createdAt *time.Time
	if !s.StartTime.IsZero() {
		t := s.StartTime
		createdAt = &t
	}
	return CloudSnapshot{
		ExternalID:     s.SnapshotId,
		RegionID:       a.regionID,
		Name:           s.GetName(),
		Status:         normalizeSnapshotStatus(s.State),
		DiskExternalID: s.VolumeId,
		SizeGB:         int(s.VolumeSize),
		CreatedAtCloud: createdAt,
		Tags:           awsTagsMap(&s.AwsTags),
	}, nil
}

func (a *awsRegionAdapter) DeleteSnapshot(ctx context.Context, snapshotExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeleteSnapshot(snapshotExternalID)
}

func (a *awsRegionAdapter) DeleteImage(ctx context.Context, imageExternalID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.region.DeleteImage(imageExternalID)
}
