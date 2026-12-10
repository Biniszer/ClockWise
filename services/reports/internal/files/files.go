package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type Store struct {
	client   *s3.Client
	uploader *transfermanager.Client
	bucket   string
}

func New(endpoint, region, key, secret, bucket string) *Store {
	client := s3.New(s3.Options{
		Region:                     region,
		Credentials:                aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(key, secret, "")),
		BaseEndpoint:               aws.String(endpoint),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &Store{client: client, uploader: transfermanager.New(client, func(o *transfermanager.Options) {
		o.PartSizeBytes = 5 << 20
		o.Concurrency = 2
	}), bucket: bucket}
}

func FromEnv(bucket string, lookup func(string) (string, bool)) (*Store, error) {
	values := map[string]string{}
	var missing []string
	for _, n := range []string{"AWS_ENDPOINT", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		v, _ := lookup(n)
		if values[n] = strings.TrimSpace(v); values[n] == "" {
			missing = append(missing, n+": required")
		}
	}
	if len(missing) > 0 {
		return nil, errors.New("invalid configuration:\n" + strings.Join(missing, "\n"))
	}
	region, _ := lookup("AWS_REGION")
	if region == "" {
		region = "us-east-1"
	}
	return New(values["AWS_ENDPOINT"], region, values["AWS_ACCESS_KEY_ID"], values["AWS_SECRET_ACCESS_KEY"], bucket), nil
}

func FromProcess(bucket string) (*Store, error) { return FromEnv(bucket, os.LookupEnv) }

func (s *Store) Put(ctx context.Context, key string, body io.Reader) error {
	if _, err := s.uploader.UploadObject(ctx, &transfermanager.UploadObjectInput{Bucket: &s.bucket, Key: &key, Body: body}); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

func (s *Store) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	return out.Body, nil
}

func (s *Store) Range(ctx context.Context, key string, from, to int64) ([]byte, error) {
	r := fmt.Sprintf("bytes=%d-%d", from, to-1)
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &key, Range: &r})
	if err != nil {
		return nil, fmt.Errorf("get %s %s: %w", key, r, err)
	}
	defer func() { _ = out.Body.Close() }()
	return io.ReadAll(out.Body)
}

func (s *Store) Delete(ctx context.Context, keys ...string) error {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.bucket, Key: &k}); err != nil {
			return fmt.Errorf("delete %s: %w", k, err)
		}
	}
	return nil
}

func (s *Store) EnsureBucket(ctx context.Context) error {
	if _, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &s.bucket}); err == nil {
		return nil
	}
	if _, err := s.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &s.bucket}); err != nil {
		return fmt.Errorf("create bucket %s: %w", s.bucket, err)
	}
	return nil
}
